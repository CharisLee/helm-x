package codexcfg

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrHomeNotFound     = errors.New("codexcfg: 未找到 codex 配置目录")
	ErrConfigNotFound   = errors.New("codexcfg: 未找到 config.toml")
	ErrUnsupportedForm  = errors.New("codexcfg: 配置包含本包不支持的 TOML 形态")
	ErrKeyNotFound      = errors.New("codexcfg: 未找到指定的键")
	ErrTableNotFound    = errors.New("codexcfg: 未找到指定的表")
	ErrNoBackup         = errors.New("codexcfg: 没有可用的完整备份")
	ErrNoProxyBackup    = errors.New("codexcfg: 没有 base_url 还原点")
	ErrNoActiveProvider = errors.New("codexcfg: 配置中没有激活的 provider")
)

// LineKind 是行级模型的分类。只识别结构，不解析值语义。
type LineKind uint8

const (
	LineBlank      LineKind = iota // 空行或纯空白
	LineComment                    // 以 # 开头的行（允许前导空白）
	LineTable                      // [table] 或 [a.b.c]
	LineArrayTable                 // [[array of tables]]
	LineKV                         // key = value
	LineOther                      // 无法归类（如续行）—— 视为不支持
)

// Line 是文档中的一行。
//
// Raw 含行尾换行符（若有）。改值时只替换 ValueRange 区间，
// 行内其他字节（缩进、键名、等号周围的空格）保持不变。
type Line struct {
	Kind LineKind
	Raw  []byte

	// 仅 LineTable：表名（已去引号、已展开点分）
	Table []string

	// 仅 LineKV
	Key        string // 已去引号
	KeyRange   [2]int // Key 在 Raw 中的 [start,end)
	ValueRange [2]int // 值在 Raw 中的 [start,end)，不含行尾换行

	// 该行所处的表路径（"" 表示顶层）。键行与表头行都记录，
	// 便于判断某个键属于哪个表。
	Scope []string

	// ReadOnly 表示该行落在某个 [[array of tables]] 元素之内（含其子表）。
	//
	// 数组表元素没有稳定的键路径（同名键会出现在多个元素里，TOML 规定
	// 后续引用指向"最近定义的元素"），因此这类行**只保留字节、不参与任何
	// 点修改**：Get / SetString / SetRaw 都会跳过它们，Tables()/HasTable()
	// 也不把数组表算作普通表。未改动的行仍然逐字节不变（INV-6）。
	ReadOnly bool
}

// Doc 是行级文档模型。
//
// 保持原始行的切片，任何修改都通过重写单行的 Raw 完成，
// 未触碰的行逐字节保留（INV-6）。
type Doc struct {
	lines []Line
	eol   string // "\n" 或 "\r\n"
}

// ParseDoc 解析原始字节为行级文档。
//
// 检测到不支持的形态（多行字符串）时返回 ErrUnsupportedForm，
// 调用方应拒绝写入而不是猜测（ADR-001）。
//
// [[array of tables]] **是支持的**（issue #10 / #11）：Codex 桌面版每次改技能
// 开关、或 cc-switch 切 provider，都会把 config.toml 重写成 [[skills.config]]
// 之类的形态，旧实现整份拒绝 → helmx 自检 FAIL、apply/守护全线失败。
// 现在识别其结构并原样保留字节，但元素内的行标记 ReadOnly，不参与点修改。
//
// 多行**值**是支持的（2026-10 audit）：TOML 允许
//
//	notify = [
//	  "a",
//	  "b",
//	]
//
// 这种写法完全合法，codex 自己的默认配置就可能这么写。旧实现把续行判成
// "无法解析的行"→ 整份配置拒绝解析 → apply / 自检 / 守护全线失败。
// 现在按"值未闭合就继续吸收后续行"处理，行的 Raw 覆盖整段，未改动行
// 仍然逐字节保留（INV-6）。
func ParseDoc(raw []byte) (*Doc, error) {
	d := &Doc{eol: detectEOL(raw)}

	rest := raw
	for len(rest) > 0 {
		var merged []byte
		for {
			line, next := nextLine(rest)
			merged = append(merged, line...)
			parsed, err := classify(merged)
			if err != nil {
				return nil, err
			}
			// 值已闭合（或不是键值行）：这一行就是完整的
			if parsed.Kind != LineKV || valueBalanced(merged, parsed.ValueRange) {
				d.lines = append(d.lines, parsed)
				rest = next
				break
			}
			if next == nil {
				return nil, fmt.Errorf("%w: 值未闭合（文件结束）", ErrUnsupportedForm)
			}
			rest = next
		}
	}

	// 第二遍：填充每行的 Scope，并标记落在数组表元素内的行。
	//
	// 数组表路径一旦出现过就**永久**留在 arrayPaths 里：TOML 规定对数组表的
	// 引用指向"最近定义的元素"，中间即使插了无关的表头，[a.b] 仍然属于
	// [[a]] 的元素。只看"当前是否刚进入数组表"会把这类行误判成可改写的普通表。
	scope := []string(nil)
	var arrayPaths [][]string
	for i := range d.lines {
		switch d.lines[i].Kind {
		case LineTable, LineArrayTable:
			scope = d.lines[i].Table
			d.lines[i].Scope = append([]string(nil), scope...)
			if d.lines[i].Kind == LineArrayTable {
				arrayPaths = append(arrayPaths, d.lines[i].Table)
			}
		case LineKV:
			d.lines[i].Scope = append([]string(nil), scope...)
		}
		d.lines[i].ReadOnly = underAnyArray(d.lines[i].Scope, arrayPaths)
	}
	return d, nil
}

// underAnyArray 判断 scope 是否等于某个数组表路径，或是它的子路径。
func underAnyArray(scope []string, arrays [][]string) bool {
	for _, a := range arrays {
		if len(scope) < len(a) {
			continue
		}
		match := true
		for i := range a {
			if scope[i] != a[i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// nextLine 取一行（含行尾换行符）并返回剩余字节。
func nextLine(rest []byte) (line, next []byte) {
	idx := bytes.IndexByte(rest, '\n')
	if idx < 0 {
		return rest, nil
	}
	return rest[:idx+1], rest[idx+1:]
}

// valueBalanced 判断一个值区间的括号/引号是否闭合。
//
// 用于识别多行值（数组、行内表）。多行字符串（""" / ”'）已在 classify
// 里被拒绝，因此这里只需处理 [] {} 与引号。
func valueBalanced(raw []byte, vr [2]int) bool {
	if vr[1] > len(raw) || vr[0] > vr[1] || vr[0] < 0 {
		return false
	}
	depth := 0
	inQuote := byte(0)
	for i := vr[0]; i < vr[1]; i++ {
		c := raw[i]
		if inQuote != 0 {
			if c == '\\' && inQuote == '"' {
				i++
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			inQuote = c
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		}
	}
	return inQuote == 0 && depth <= 0
}

// Bytes 序列化回字节。未修改的行与输入逐字节一致。
func (d *Doc) Bytes() []byte {
	var buf bytes.Buffer
	for _, l := range d.lines {
		buf.Write(l.Raw)
	}
	return buf.Bytes()
}

// EOL 返回探测到的行尾风格。写回新行时按它保持一致（CRLF 文件不能混入 LF）。
func (d *Doc) EOL() string { return d.eol }

// classify 判断单行的类别。
func classify(raw []byte) (Line, error) {
	ln := Line{Raw: raw}
	body := trimEOL(raw)
	trimmed := bytes.TrimLeft(body, " \t")

	if len(trimmed) == 0 {
		ln.Kind = LineBlank
		return ln, nil
	}
	if trimmed[0] == '#' {
		ln.Kind = LineComment
		return ln, nil
	}

	// 多行字符串：不支持的形态，检测到即拒绝（ADR-001）
	if bytes.Contains(body, []byte(`"""`)) || bytes.Contains(body, []byte("'''")) {
		return ln, fmt.Errorf("%w: 多行字符串", ErrUnsupportedForm)
	}

	// [[array of tables]]：识别结构、保留字节，元素内的行在第二遍标 ReadOnly。
	if bytes.HasPrefix(trimmed, []byte("[[")) {
		table, ok := parseArrayTableHeader(trimmed)
		if !ok {
			return ln, fmt.Errorf("%w: 无法解析的数组表头 %q", ErrUnsupportedForm, trimmed)
		}
		ln.Kind = LineArrayTable
		ln.Table = table
		return ln, nil
	}

	if trimmed[0] == '[' {
		table, ok := parseTableHeader(trimmed)
		if !ok {
			return ln, fmt.Errorf("%w: 无法解析的表头 %q", ErrUnsupportedForm, trimmed)
		}
		ln.Kind = LineTable
		ln.Table = table
		return ln, nil
	}

	// key = value
	eq := bytes.IndexByte(trimmed, '=')
	if eq <= 0 {
		// 非注释、非表头、无等号：视为续行或异常，拒绝
		return ln, fmt.Errorf("%w: 无法解析的行 %q", ErrUnsupportedForm, trimmed)
	}
	keyRaw := bytes.TrimRight(trimmed[:eq], " \t")
	key, ok := unquoteKey(keyRaw)
	if !ok {
		return ln, fmt.Errorf("%w: 无法解析的键 %q", ErrUnsupportedForm, keyRaw)
	}

	// 计算 Key / Value 的区间。
	//
	// 注意：body 是 raw 去掉行尾换行后的切片，两者**前缀相同**，
	// 因此 body 上的偏移可直接用于 raw —— 只要不越过 body 的末尾。
	lead := len(body) - len(trimmed) // 前导空白长度
	keyStart := lead
	keyEnd := keyStart + len(keyRaw)

	valStart := lead + eq + 1
	for valStart < len(body) && (body[valStart] == ' ' || body[valStart] == '\t') {
		valStart++
	}
	// 行尾注释：找到未被引号包裹的 '#' 作为值结束点。
	valEnd := stripInlineComment(body, valStart)

	ln.Kind = LineKV
	ln.Key = key
	ln.KeyRange = [2]int{keyStart, keyEnd}
	ln.ValueRange = [2]int{valStart, valEnd}
	return ln, nil
}

func trimEOL(b []byte) []byte {
	return bytes.TrimRight(b, "\r\n")
}

// parseTableHeader 解析 [a.b.c] 或 [a."b.c"]。
func parseTableHeader(trimmed []byte) ([]string, bool) {
	end := bytes.LastIndexByte(trimmed, ']')
	if end < 0 {
		return nil, false
	}
	inner := trimmed[1:end]
	// 去掉尾随注释（引号内的 '#' 属于表名，不是注释）
	if h := indexUnquotedHash(inner); h >= 0 {
		inner = bytes.TrimRight(inner[:h], " \t")
	}
	if len(inner) == 0 {
		return nil, false
	}
	return splitDottedKey(inner)
}

// parseArrayTableHeader 解析 [[a.b]] 或 [[a."b.c"]]（允许行尾注释）。
//
// 先剥掉引号之外的注释再要求行尾是 "]]" —— 否则 [[a]] # note 会被
// 最后一个 ']' 误导成内含注释的普通表头。
func parseArrayTableHeader(trimmed []byte) ([]string, bool) {
	body := trimmed
	if h := indexUnquotedHash(body); h >= 0 {
		body = bytes.TrimRight(body[:h], " \t")
	}
	if len(body) < 5 || !bytes.HasPrefix(body, []byte("[[")) || !bytes.HasSuffix(body, []byte("]]")) {
		return nil, false
	}
	inner := body[2 : len(body)-2]
	if len(inner) == 0 || containsUnquotedBracket(inner) {
		return nil, false
	}
	return splitDottedKey(inner)
}

// containsUnquotedBracket 判断 b 中是否存在引号之外的 '[' 或 ']'。
//
// 数组表头 [[a.b]] 的内层不应再有裸方括号 —— [[a]]]、[[a]] b]] 这类畸形
// 写法必须拒绝，而不是猜一个表名（ADR-001「看不懂就拒绝」）。
func containsUnquotedBracket(b []byte) bool {
	inQuote := byte(0)
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inQuote != 0 {
			if c == '\\' && inQuote == '"' {
				i++
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			inQuote = c
		case '[', ']':
			return true
		}
	}
	return false
}

// indexUnquotedHash 返回第一个不在引号内的 '#' 下标，没有则返回 -1。
func indexUnquotedHash(b []byte) int {
	inQuote := byte(0)
	for i := 0; i < len(b); i++ {
		c := b[i]
		if inQuote != 0 {
			if c == '\\' && inQuote == '"' {
				i++
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			inQuote = c
		case '#':
			return i
		}
	}
	return -1
}

// splitDottedKey 按点切分，正确处理带引号的段。
// `plugins."visualize@openai-bundled"` → ["plugins", "visualize@openai-bundled"]
func splitDottedKey(b []byte) ([]string, bool) {
	var parts []string
	var cur []byte
	inQuote := byte(0)

	flush := func() bool {
		seg := bytes.TrimSpace(cur)
		if len(seg) == 0 {
			return false
		}
		s, ok := unquoteKey(seg)
		if !ok {
			return false
		}
		parts = append(parts, s)
		cur = nil
		return true
	}

	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case inQuote != 0:
			cur = append(cur, c)
			if c == inQuote {
				inQuote = 0
			}
		case c == '"' || c == '\'':
			inQuote = c
			cur = append(cur, c)
		case c == '.':
			if !flush() {
				return nil, false
			}
		default:
			cur = append(cur, c)
		}
	}
	if inQuote != 0 {
		return nil, false
	}
	if !flush() {
		return nil, false
	}
	return parts, true
}

// unquoteKey 去掉键两侧的引号。
func unquoteKey(b []byte) (string, bool) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return "", false
	}
	if b[0] == '"' || b[0] == '\'' {
		q := b[0]
		if len(b) < 2 || b[len(b)-1] != q {
			return "", false
		}
		inner := b[1 : len(b)-1]
		// 基本转义处理（键名里罕见，但 spec 允许）
		if q == '"' && bytes.ContainsRune(inner, '\\') {
			s, err := unescapeBasic(string(inner))
			if err != nil {
				return "", false
			}
			return s, true
		}
		return string(inner), true
	}
	return string(b), true
}

func unescapeBasic(s string) (string, error) {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			sb.WriteByte(s[i])
			continue
		}
		i++
		if i >= len(s) {
			return "", errors.New("trailing backslash")
		}
		switch s[i] {
		case 'n':
			sb.WriteByte('\n')
		case 't':
			sb.WriteByte('\t')
		case 'r':
			sb.WriteByte('\r')
		case '"':
			sb.WriteByte('"')
		case '\\':
			sb.WriteByte('\\')
		default:
			sb.WriteByte(s[i])
		}
	}
	return sb.String(), nil
}

// stripInlineComment 返回值的结束位置，排除行尾注释。
//
// 规则：只有在引号已闭合、且 '#' 之前的最后一个非空白字符之后才可能是注释。
// 这样 `model = "a#b"` 与 `key = value # note` 都能正确处理。
//
// 多行值（2026-10 audit）：`[` / `{` 尚未闭合时，'#' 属于数组/行内表内部的
// 注释行，不是值的结束点 —— 否则多行数组会被切成"半截值 + 后续行无法解析"。
func stripInlineComment(body []byte, valStart int) int {
	inQuote := byte(0)
	depth := 0
	lastNonWS := valStart
	for i := valStart; i < len(body); i++ {
		c := body[i]
		if inQuote != 0 {
			lastNonWS = i + 1 // 消费该字符（含结束引号）
			if c == '\\' && inQuote == '"' {
				if i+1 < len(body) {
					lastNonWS = i + 2 // 跳过被转义的字符
				}
				i++
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			inQuote = c
			lastNonWS = i + 1
		case '[', '{':
			depth++
			lastNonWS = i + 1
		case ']', '}':
			if depth > 0 {
				depth--
			}
			lastNonWS = i + 1
		case '#':
			if depth > 0 {
				lastNonWS = i + 1 // 数组内部注释：跳过，不结束值
				continue
			}
			return lastNonWS
		case ' ', '\t', '\n', '\r':
			// 空白不计入，但也不结束；若后面还有非空白会继续推进
		default:
			lastNonWS = i + 1
		}
	}
	return len(body)
}
