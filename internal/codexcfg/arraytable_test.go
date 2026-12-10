package codexcfg

import (
	"bytes"
	"strings"
	"testing"
)

// 本文件守 issue #10 / #11 的修复：
//
// Codex 桌面版每次改技能开关、或 cc-switch 切 provider，都可能把 config.toml
// 重写成 [[skills.config]] 之类的数组表形态。旧实现在解析阶段就整份拒绝
// （ErrUnsupportedForm: [[array of tables]]），于是 helmx 自检第 2 项必 FAIL，
// apply / 守护 / 代理启动全线失败 —— 用过桌面版技能开关的人都会中。
//
// 现在的契约：
//   - 数组表是**合法形态**，ParseDoc 必须接受，且往返逐字节不变（INV-6）；
//   - 元素内的行标记 ReadOnly：不参与 Get / SetString / SetRaw，
//     Tables() / HasTable() 也不把数组表算作普通表；
//   - 数组表之外的普通表与顶层键照常可读可改 —— 这正是修复的意义。

// skillsConfigSrc 复刻 issue #11 的现场形态：三个技能元素 + 之后仍有普通表。
// 关键在于数组表之后还有内容 —— 解析或往返时丢字节会立刻暴露。
const skillsConfigSrc = `model = "gpt-6-sol"
model_provider = "1145"

[[skills.config]]
name = "alpha"
enabled = true

[[skills.config]]
name = "beta"
enabled = false

[model_providers.1145]
base_url = "https://example.invalid/v1"
wire_api = "responses"
`

// 守：数组表不再让整份配置解析失败，且普通表照常可读。
func TestArrayTableParsesAndKeepsStructure(t *testing.T) {
	d, err := ParseDoc([]byte(skillsConfigSrc))
	if err != nil {
		t.Fatalf("含 [[array of tables]] 的配置必须能解析，实际报错: %v", err)
	}

	// 数组表之后的普通表仍然可读 —— 这正是 issue #11 里拿不到的部分。
	if !d.HasTable([]string{"model_providers", "1145"}) {
		t.Errorf("应找到 [model_providers.1145]，实际表列表 = %v", d.Tables())
	}
	if got, ok := d.GetString([]string{"model_providers", "1145"}, "base_url"); !ok ||
		got != "https://example.invalid/v1" {
		t.Errorf("base_url = %q (ok=%v)，want 原始上游", got, ok)
	}
	if got, ok := d.GetString(nil, "model_provider"); !ok || got != "1145" {
		t.Errorf("顶层 model_provider = %q (ok=%v)", got, ok)
	}
}

// 守 INV-6：解析未修改的文档后 Bytes() 必须与输入逐字节相同。
// 数组表是新增的结构分支，往返丢/重字节会在这里立刻暴露。
func TestArrayTablePreservesBytes(t *testing.T) {
	d, err := ParseDoc([]byte(skillsConfigSrc))
	if err != nil {
		t.Fatalf("ParseDoc: %v", err)
	}
	if got := d.Bytes(); !bytes.Equal(got, []byte(skillsConfigSrc)) {
		t.Errorf("往返后字节不一致:\n got=%q\nwant=%q", string(got), skillsConfigSrc)
	}
}

// 守：数组表**不**算普通表。HasTable 若返回 true，Apply 就会把
// [[model_providers.x]] 里的 base_url 当成可改写的目标 —— 而同名键可能出现在
// 多个元素里，TOML 规定后续引用指向最近定义的元素，猜错就改到别的 provider。
func TestArrayTableIsNotAPlainTable(t *testing.T) {
	d, err := ParseDoc([]byte(skillsConfigSrc))
	if err != nil {
		t.Fatalf("ParseDoc: %v", err)
	}
	if d.HasTable([]string{"skills", "config"}) {
		t.Error("数组表不应被 HasTable 当作普通表")
	}
	for _, tb := range d.Tables() {
		if strings.Join(tb, ".") == "skills.config" {
			t.Errorf("Tables() 不应包含数组表，实际 = %v", d.Tables())
		}
	}
}

// 守：元素内的键不参与取值，也不参与改写。
// name 在两个元素里都出现，没有唯一的键路径 —— 必须拒绝而不是挑一个。
func TestArrayTableElementsAreReadOnly(t *testing.T) {
	d, err := ParseDoc([]byte(skillsConfigSrc))
	if err != nil {
		t.Fatalf("ParseDoc: %v", err)
	}

	if raw, ok := d.Get([]string{"skills", "config"}, "name"); ok {
		t.Errorf("数组表元素内的键不应被取到，实际 = %q", string(raw))
	}
	if err := d.SetString([]string{"skills", "config"}, "enabled", "true"); err == nil {
		t.Error("数组表元素内的键不应被改写")
	}
	if err := d.SetRaw([]string{"skills", "config"}, "name", []byte(`"x"`)); err == nil {
		t.Error("数组表元素内的键不应被 SetRaw 改写")
	}

	// 拒绝改写之后文档必须原样不变。
	if got := d.Bytes(); !bytes.Equal(got, []byte(skillsConfigSrc)) {
		t.Errorf("被拒绝的改写仍动了字节:\n got=%q\nwant=%q", string(got), skillsConfigSrc)
	}
}

// 守：顶层插入必须停在数组表头之前，不能落进第一个元素里。
func TestInsertTopLevelStopsBeforeArrayTable(t *testing.T) {
	d, err := ParseDoc([]byte(skillsConfigSrc))
	if err != nil {
		t.Fatalf("ParseDoc: %v", err)
	}
	if err := d.InsertTopLevelRaw("tool_output_token_limit", []byte("8000")); err != nil {
		t.Fatalf("InsertTopLevelRaw: %v", err)
	}
	out := string(d.Bytes())
	idx := strings.Index(out, "tool_output_token_limit")
	arr := strings.Index(out, "[[skills.config]]")
	if idx < 0 {
		t.Fatalf("新键未写入:\n%s", out)
	}
	if idx > arr {
		t.Errorf("新键被插进数组表元素里（idx=%d, 首个数组表头=%d）:\n%s", idx, arr, out)
	}
}

// 守：改写普通表不会碰数组表元素，且除目标值外逐字节不变。
func TestSetStringLeavesArrayTableUntouched(t *testing.T) {
	const newURL = "http://127.0.0.1:1800/v1"
	d, err := ParseDoc([]byte(skillsConfigSrc))
	if err != nil {
		t.Fatalf("ParseDoc: %v", err)
	}
	if err := d.SetString([]string{"model_providers", "1145"}, "base_url", newURL); err != nil {
		t.Fatalf("SetString: %v", err)
	}
	want := strings.Replace(skillsConfigSrc, "https://example.invalid/v1", newURL, 1)
	if got := string(d.Bytes()); got != want {
		t.Errorf("除目标值外还改了别的:\n got=%q\nwant=%q", got, want)
	}
}

// 守：完整 apply → remove 往返在含数组表的配置上仍然逐字节一致（INV-6）。
func TestArrayTableApplyRemoveRoundTrip(t *testing.T) {
	h := newTestHome(t, skillsConfigSrc)
	err := h.Update(func(d *Doc) error {
		if err := d.SetString([]string{"model_providers", "1145"}, "base_url", "http://127.0.0.1:1800/v1"); err != nil {
			return err
		}
		for _, kv := range ContextDefaultKeys {
			if err := d.InsertTopLevelRaw(kv.Key, []byte(kv.Val)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if st := h.CheckInjection(); !st.Injected {
		t.Fatalf("apply 后应报告已注入，MissingKeys=%v", st.MissingKeys)
	}
	if err := h.RestoreFromBackup(); err != nil {
		t.Fatalf("RestoreFromBackup: %v", err)
	}
	if got := readFile(t, h.ConfigPath()); !bytes.Equal(got, []byte(skillsConfigSrc)) {
		t.Errorf("还原后不是逐字节一致:\n got=%q\nwant=%q", got, skillsConfigSrc)
	}
}

// 守表头解析的边界：数组表头可带行尾注释、带引号的段，
// 且 [[a]] 里的子表 [a.b] 仍然属于数组表元素（TOML 的最近元素规则）。
func TestArrayTableHeaderVariants(t *testing.T) {
	src := `[[skills.config]] # 行尾注释
name = "alpha"

[skills.config.env]
KEY = "v"

[[plugins."visualize@openai-bundled"]]
enabled = true

[model_providers.x]
base_url = "https://up.invalid/v1"
`

	d, err := ParseDoc([]byte(src))
	if err != nil {
		t.Fatalf("ParseDoc: %v", err)
	}
	if !bytes.Equal(d.Bytes(), []byte(src)) {
		t.Errorf("往返后字节不一致:\n got=%q", d.Bytes())
	}
	// 子表仍属数组元素：不可改写。
	if err := d.SetString([]string{"skills", "config", "env"}, "KEY", "other"); err == nil {
		t.Error("数组表元素的子表不应被改写")
	}
	// 数组表之外的普通表照常可改。
	if err := d.SetString([]string{"model_providers", "x"}, "base_url", "https://other.invalid/v1"); err != nil {
		t.Errorf("普通表应可改写: %v", err)
	}
}
