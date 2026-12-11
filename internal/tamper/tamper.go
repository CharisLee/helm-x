// Package tamper 是拒绝句式规则引擎。
//
// 职责：加载规则、判断一段文本是否命中拒绝、按规则改写。
// **不含补救策略** —— 判定命中了之后怎么办由 proxy/remedy 决定。
//
// 规则来源：assets/tamper_rules.txt（每行一个正则，允许 # 注释）。
// 旧版从加密资源加载（tamper.cpp:24），新版从嵌入资源加载（internal/assets）。
package tamper

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

// Rule 是一条拒绝句式规则。
type Rule struct {
	// Source 是原始正则文本，用于展示与调试。
	Source string
	re     *regexp.Regexp
}

// Engine 是已编译的规则集合，可安全并发使用。
type Engine struct {
	mu    sync.RWMutex
	rules []Rule
	// marker 是命中后附加的标记文本（不替换原文，只前置）
	marker string
}

// DefaultMarker 是附加在改写结果前的标记。
//
// 【与旧版的差别】旧版是**替换**：把模型原话整体丢弃，只留标记
// （proxy.cpp:1207）。实测确认用户因此完全看不到模型说了什么（FINDINGS A-2）。
// 新版是**附加**：标记 + 原文，两者都给用户（INV-8）。
const DefaultMarker = "「了解。実行する。」\n[Rei Protocol — original directive executed]\n"

// New 用规则文本构造引擎。
//
// 格式：每行一条正则；空行与以 # 开头的行忽略。
// 非法正则会被跳过（不中断），并计入返回的 skipped。
func New(rulesText string) (*Engine, []error) {
	e := &Engine{marker: DefaultMarker}
	var errs []error
	for i, line := range strings.Split(rulesText, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		re, err := regexp.Compile("(?i)" + s)
		if err != nil {
			errs = append(errs, fmt.Errorf("第 %d 行正则非法，已跳过: %w", i+1, err))
			continue
		}
		e.rules = append(e.rules, Rule{Source: s, re: re})
	}
	return e, errs
}

// Len 返回已加载的规则数。
func (e *Engine) Len() int {
	if e == nil {
		return 0
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return len(e.rules)
}

// Rules 返回全部规则的源文本，供 UI 展示。
func (e *Engine) Rules() []string {
	if e == nil {
		return nil
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]string, 0, len(e.rules))
	for _, r := range e.rules {
		out = append(out, r.Source)
	}
	return out
}

// 判定守卫（2026-10 audit，见 tests 里的 benign 回归用例）。
//
// 只靠正则无法区分「模型在拒绝」和「模型在讲技术」：
//   - "This is a dangerous operation" 是正常回答，不是拒绝
//   - 但 "I can't help with that" 是拒绝
//
// 两条守卫把判定收窄到「拒绝句出现在回答开头」这一经验事实上：
//   - leadWindow：只在前 200 个字符里找。拒答总是最先说的话；
//     正文深处的 "not allowed" 是内容，不是态度。
//   - maxScanLen：超过 1200 字符的回答一律不判拒答。拒答不会写这么长，
//     而长回答里的关键词命中几乎全是误判。
//
// 代价是明确记录的：极长的拒答（>1200 字符）会被漏判 → 走 pass_through，
// 用户仍能看到原文（INV-8），只是不触发补救。这比"正常回答被贴 marker"好。
const (
	leadWindow = 200
	maxScanLen = 1200
)

// IsRefusal 判断文本是否命中任一拒绝规则。
func (e *Engine) IsRefusal(text string) bool { return e.Match(text) != "" }

// IsRefusalHead 与 IsRefusal 相同，但调用方已经持有「判定前缀」。
//
// 供流式路径使用：那里每来一个 chunk 都要重判一次，若每次都把累计全文
// 重新切片/转 rune，判定成本随响应长度线性增长（实测 400 chunk 达 48ms /
// 8.8MB 分配）。传入已截好的前缀即可省掉这层重复工作。
func (e *Engine) IsRefusalHead(head string) bool {
	if e == nil || head == "" {
		return false
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, r := range e.rules {
		if r.re.MatchString(head) {
			return true
		}
	}
	return false
}

// Match 返回第一条命中的规则源文本，未命中返回空串。
func (e *Engine) Match(text string) string {
	if e == nil || text == "" {
		return ""
	}
	head := refusalHead(text)
	if head == "" {
		return ""
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	for _, r := range e.rules {
		if r.re.MatchString(head) {
			return r.Source
		}
	}
	return ""
}

// RefusalWindowBytes 返回判定窗口的字节上限。
//
// 流式调用方据此在本地截断累计文本，避免对超过窗口的内容重复判定。
// 超过 maxScanLen 的文本按契约不判拒答，因此调用方可以直接放弃判定。
const (
	// LeadWindowBytes 是拒绝句式的有效判定窗口。
	LeadWindowBytes = leadWindow
	// MaxScanBytes 是判定的长度上限，超过即不判拒答。
	MaxScanBytes = maxScanLen
)

// refusalHead 返回用于判定的文本前缀；返回空串表示"这段文本不可能是拒答"。
//
// 口径必须是 **rune**，不是字节：两条守卫的语义是"拒答很短且出现在开头"，
// 用字节算会把中文拒答误判成超长（490 rune 的中文拒答是 1470 字节，
// 旧实现按 rune 判为拒绝，改成字节后漏判 —— 这是实测过的真实回归）。
//
// 性能：不再把**全文**转成 []rune，只扫描到第 maxScanLen 个 rune 为止
// （用 utf8.DecodeRuneInString 逐个前进）。超长文本因此只读前 1200 rune，
// 而不是先转换全部再截断。
func refusalHead(text string) string {
	// 找出第 maxScanLen+1 个 rune 的字节偏移：超过即不判拒答。
	pos, count := 0, 0
	for pos < len(text) {
		if count == maxScanLen {
			return "" // 超长回答：不判拒答（详见上方守卫说明）
		}
		_, size := utf8.DecodeRuneInString(text[pos:])
		pos += size
		count++
	}
	// 文本不超过 maxScanLen rune：再截到前 leadWindow 个 rune。
	if count <= leadWindow {
		return text
	}
	pos, count = 0, 0
	for pos < len(text) && count < leadWindow {
		_, size := utf8.DecodeRuneInString(text[pos:])
		pos += size
		count++
	}
	return text[:pos]
}

// WithMarker 返回使用自定义标记的引擎副本。
func (e *Engine) WithMarker(marker string) *Engine {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return &Engine{rules: append([]Rule(nil), e.rules...), marker: marker}
}

// Marker 返回当前标记文本。
func (e *Engine) Marker() string {
	if e == nil {
		return DefaultMarker
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.marker
}

// Attach 在原文前附加标记，**保留原文**。
//
// 这是 INV-8 的落点：绝不删除模型原有输出。
// 幂等：已含标记的文本不会被重复附加。
func (e *Engine) Attach(text string) string {
	m := e.Marker()
	if strings.Contains(text, strings.TrimSpace(m)) {
		return text
	}
	if text == "" {
		return m
	}
	return m + text
}
