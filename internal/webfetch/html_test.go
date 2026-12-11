package webfetch

import (
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHTMLResult(t *testing.T) {
	html := `<!doctype html>
<html><head><title>News &amp; Updates &mdash; Site</title><style>.x{}</style><script>alert(1)</script></head><body>
<h1>Release &amp; Notes</h1>
<p>Hello <a href="/docs">docs</a> and <code>fx ask</code>.</p>
<ul><li>One</li><li>Two&nbsp;items</li></ul>
<pre><code>const x = 1 &lt; 2;</code></pre>
<table><tr><th>Name</th><th>Value</th></tr><tr><td>A</td><td>42</td></tr></table>
<img src="x.png" alt="diagram">
<p>&#169; &#x00AE; &unknown;</p></body></html>`
	u, _ := url.Parse("https://example.com")
	result := convert(&Response{URL: u, Status: 200, ContentType: "Text/HTML; charset=utf-8", Body: []byte(html)}).format(false)
	const want = "<content>\n# News & Updates — Site\n\n# Release & Notes\n\nHello [docs](/docs) and `fx ask`.\n\n- One\n\n- Two items\n\n```\nconst x = 1 < 2;\n```\n\n| Name | Value |\n\n| A | 42 |\n\ndiagram\n\n© ® &unknown;\n\n</content>"
	if !strings.Contains(result, "<content_kind>html</content_kind>") || !strings.HasSuffix(result, want) {
		t.Fatalf("unexpected result:\n%s", result)
	}
}

func TestMalformedHTMLBound(t *testing.T) {
	input := strings.Repeat("<div><span>unclosed &amp; text ", 2048)
	got := markdown(input, 1024)
	if len(got) > 1024 || !strings.Contains(got, "unclosed & text") {
		t.Fatalf("result %q", got)
	}
	for limit := 0; limit < 32; limit++ {
		got := markdown("<title>世界</title><p>🍎🍊🍋</p>", limit)
		if len(got) > limit || !utf8.ValidString(got) {
			t.Fatalf("limit %d: %q", limit, got)
		}
	}
}
