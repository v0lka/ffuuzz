package findingreport

import (
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func TestMarkdownKeepsEscapedBracketsLiteral(t *testing.T) {
	input := `\[untrusted\](javascript:alert%281%29)`
	want := `\\\[untrusted\\\](javascript:alert%281%29)`
	if got := md(input); got != want {
		t.Fatalf("backslash cancelled bracket escaping: %q", got)
	}
	r := Report{SchemaVersion: 1, Redacted: true, Entries: []Entry{{Finding: model.Finding{ID: input, Endpoint: input}}}}
	exported, err := Render(r, "markdown")
	if err != nil || strings.Count(exported.Content, want) < 2 {
		t.Fatal("finding export lost literal Markdown escaping", err)
	}
	if md(`a\b & <c> [d]`) != `a\\b &amp; &lt;c&gt; \[d\]` {
		t.Fatal("ordinary backslashes or existing HTML escaping changed")
	}
}
