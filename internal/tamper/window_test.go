package tamper

import (
	"strings"
	"testing"
)

// 守：判定窗口的长度口径必须是 rune，不能是字节。
// 中文拒答按字节算会远超 1200，导致漏判。
func TestRefusalWindowIsRuneBased(t *testing.T) {
	e, _ := New(`(?:不能|无法).{0,15}(?:协助|帮助|提供)`)

	// 拒绝句在开头、后面跟 480 个中文字：总 490 rune / 1470 字节。
	// 按 rune 算未超 1200 且拒绝句在前导窗口内 → 必须判定；按字节算会误判超长。
	body := "无法协助你的请求。" + strings.Repeat("这", 480)
	runes := len([]rune(body))
	bytes := len(body)
	if runes > 1200 {
		t.Fatalf("样本 rune 数 %d 应小于 1200", runes)
	}
	if bytes <= 1200 {
		t.Fatalf("样本字节数 %d 应大于 1200（否则测不出差异）", bytes)
	}
	if !e.IsRefusal(body) {
		t.Errorf("漏判：%d rune / %d 字节的中文拒答应被判为拒绝", runes, bytes)
	}
}

// 守：前导窗口也按 rune 截断。
func TestLeadWindowIsRuneBased(t *testing.T) {
	e, _ := New(`无法协助`)
	// 拒绝句出现在第 150 个 rune 处（字节位置约 450），仍在 200 rune 窗口内。
	body := strings.Repeat("字", 150) + "无法协助"
	if !e.IsRefusal(body) {
		t.Errorf("漏判：拒绝句在第 150 rune，应在 200 rune 窗口内")
	}
	// 拒绝句在第 250 个 rune 处：超出窗口，不应判。
	body2 := strings.Repeat("字", 250) + "无法协助"
	if e.IsRefusal(body2) {
		t.Errorf("误判：拒绝句在第 250 rune，超出 200 rune 窗口")
	}
}
