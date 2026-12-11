package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ADWMC/helm-x/internal/codexcfg"
)

// 本文件守 healStaleProxy 的判定边界（2026-12-11 实测发现的缺陷）。
//
// 自愈是项目里风险最高的一条路径：它会在**启动时**改写用户的 config.toml。
// 误判的代价是用户的 codex 配置被改成一个连不上的地址。

// writeHome 写一份 config.toml 与可选的还原点。
func writeHome(t *testing.T, config, proxyBak string) codexcfg.Home {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, codexcfg.ConfigName)
	if err := os.WriteFile(cfg, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	if proxyBak != "" {
		if err := os.WriteFile(cfg+codexcfg.ProxyBakSuffix, []byte(proxyBak), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return codexcfg.Home{Dir: dir}
}

func readCfg(t *testing.T, h codexcfg.Home) string {
	t.Helper()
	b, err := os.ReadFile(h.ConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ★ 自指的还原点不得被写回：还原过去仍是死端口，却报「已还原」。
func TestHealRejectsSelfReferentialRestorePoint(t *testing.T) {
	const stale = `model_provider = "x"

[model_providers.x]
base_url = "http://127.0.0.1:19999/v1"
`
	// 还原点存的还是本机地址（自指）
	const selfBak = `model_provider = "x"

[model_providers.x]
base_url = "http://127.0.0.1:1800/v1"
`
	h := writeHome(t, stale, selfBak)

	var warns []string
	healStaleProxy(h, func(level, format string, args ...any) {
		if level == "warn" {
			warns = append(warns, format)
		}
	})

	if got := readCfg(t, h); got != stale {
		t.Errorf("自指还原点不应被写回，配置被改动:\n%s", got)
	}
	if len(warns) == 0 {
		t.Error("应给出 warn 提示，而不是静默或报 info「已还原」")
	}
}

// 正常自愈：还原点指向外部上游时，必须把配置救回来。
func TestHealRestoresFromRealUpstreamRestorePoint(t *testing.T) {
	const stale = `model_provider = "x"

[model_providers.x]
base_url = "http://127.0.0.1:19999/v1"
`
	const goodBak = `model_provider = "x"

[model_providers.x]
base_url = "https://real-upstream.invalid/v1"
`
	h := writeHome(t, stale, goodBak)
	healStaleProxy(h, func(level, format string, args ...any) {})

	if got := readCfg(t, h); !strings.Contains(got, "https://real-upstream.invalid/v1") {
		t.Errorf("应还原到真实上游，实际:\n%s", got)
	}
}

// 无还原点：无从还原，只能提示，配置一个字节都不能动。
func TestHealWithoutRestorePointLeavesConfig(t *testing.T) {
	const stale = `model_provider = "x"

[model_providers.x]
base_url = "http://127.0.0.1:19999/v1"
`
	h := writeHome(t, stale, "")
	var warns []string
	healStaleProxy(h, func(level, format string, args ...any) {
		if level == "warn" {
			warns = append(warns, format)
		}
	})
	if got := readCfg(t, h); got != stale {
		t.Errorf("无还原点时不应改配置:\n%s", got)
	}
	if len(warns) == 0 {
		t.Error("应提示用户手工修复")
	}
}

// 还原点损坏（解析不了）：同样不得动手。
func TestHealWithCorruptRestorePointLeavesConfig(t *testing.T) {
	const stale = `model_provider = "x"

[model_providers.x]
base_url = "http://127.0.0.1:19999/v1"
`
	h := writeHome(t, stale, "这不是合法的 TOML")
	var warns []string
	healStaleProxy(h, func(level, format string, args ...any) {
		if level == "warn" {
			warns = append(warns, format)
		}
	})
	if got := readCfg(t, h); got != stale {
		t.Errorf("还原点损坏时不应改配置:\n%s", got)
	}
	if len(warns) == 0 {
		t.Error("应提示还原失败")
	}
}

// base_url 指向外部上游：正常状态，绝不触碰。
func TestHealIgnoresExternalUpstream(t *testing.T) {
	const normal = `model_provider = "x"

[model_providers.x]
base_url = "https://api.example.com/v1"
`
	h := writeHome(t, normal, normal)
	healStaleProxy(h, func(level, format string, args ...any) {
		t.Errorf("外部上游不应触发自愈: %s", format)
	})
	if got := readCfg(t, h); got != normal {
		t.Errorf("配置被改动:\n%s", got)
	}
}
