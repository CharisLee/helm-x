package selfcheck

import (
	"os"
	"path/filepath"
	"testing"
)

// 守 issue #11 的现场症状：`helmx verify` 第 2 项「配置文件可解析」报 FAIL，
// 详情是 `codexcfg: 配置包含本包不支持的 TOML 形态: [[array of tables]]`。
//
// Codex 桌面版改技能开关、或 cc-switch 切 provider 都会把 config.toml 重写成
// 数组表形态，因此这不是偶发故障，而是用过这些功能就必现。
// 修复后含数组表的配置必须能通过解析项，且数组表之外的普通表照常可读。
func TestRunParsesConfigWithArrayOfTables(t *testing.T) {
	dir := t.TempDir()
	const cfg = `model = "gpt-6-sol"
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
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", dir)

	r := Run(false, nil)

	idx := indexOfName(r.Checks, "config.toml 可解析")
	if idx < 0 {
		// 找不到该检查项说明第 1 项就失败了（home 没定位到），与本用例无关。
		t.Skipf("未找到「配置文件可解析」检查项，第 1 项可能已失败：%+v", r.Checks)
	}
	c := r.Checks[idx]
	if !c.OK {
		t.Fatalf("含 [[array of tables]] 的配置应能解析，detail=%q", c.Detail)
	}
}
