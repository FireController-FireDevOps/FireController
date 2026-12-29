package client

import "testing"

func TestCompactFindingDetailPreservesProseEntities(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"comment", "Use &lt;!-- keep --&gt; here.", "Use &lt;!-- keep --&gt; here."},
		{"numeric comment", "Use &#60;!-- keep --&#62; here.", "Use &#60;!-- keep --&#62; here."},
		{"emphasis", "Use &#42;keep&#42; here.", "Use &#42;keep&#42; here."},
		{"code", "Use &#96;keep&#96; here.", "Use &#96;keep&#96; here."},
		{"link", "Use &#91;keep&#93;&#40;here&#41;.", "Use &#91;keep&#93;&#40;here&#41;."},
		{"double entity", "Use &amp;lt; here.", "Use &amp;lt; here."},
		{"ordinary", "The operator&apos;s caf&eacute;.", "The operator's café."},
		{"inline code", "Use <code>&lt;!-- keep --&gt;</code> here.", "Use `<!-- keep -->` here."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactFindingDetail("<li><div>" + tc.body + "</div></li>"); got != tc.want {
				t.Errorf("literal prose = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCompactFindingDetailPreservesEscapedDecorations(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"odd comment", `Use \<!-- keep --> here.`, `Use \<!-- keep --> here.`},
		{"three slashes", `Use \\\<!-- keep --> here.`, `Use \\\<!-- keep --> here.`},
		{"even comment", `Use \\<!-- metadata --> here.`, `Use \\ here.`},
		{"escaped picture", `Use \<picture>keep</picture> here.`, `Use \<picture>keep</picture> here.`},
		{"escaped picture closer", `Use <picture>keep\</picture> here.`, `Use <picture>keep\</picture> here.`},
		{"real picture after escaped closer", `Use <picture>ignore\</picture>more</picture> here.`, "Use here."},
		{"even picture", `Use \\<picture>metadata</picture> here.`, `Use \\ here.`},
		{"both escaped prompt markers", `Use \<!-- ai-agent-prompt:start -->keep\<!-- ai-agent-prompt:end --> here.`, `Use \<!-- ai-agent-prompt:start -->keep\<!-- ai-agent-prompt:end --> here.`},
		{"escaped opener", `Use \<!-- ai-agent-prompt:start -->keep<!-- ai-agent-prompt:end --> here.`, `Use \<!-- ai-agent-prompt:start -->keep here.`},
		{"escaped closer", `Use <!-- ai-agent-prompt:start -->keep\<!-- ai-agent-prompt:end --> here.`, `Use keep\<!-- ai-agent-prompt:end --> here.`},
		{"real prompt after escaped marker", `Use <!-- ai-agent-prompt:start -->ignore\<!-- ai-agent-prompt:end -->more<!-- ai-agent-prompt:end --> here.`, `Use  here.`},
		{"real comment after literal", `Use \<!-- keep --> here. <!-- metadata -->`, `Use \<!-- keep --> here.`},
		{"code control", "Use `<!-- keep -->` here. <!-- metadata -->", "Use `<!-- keep -->` here."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactFindingDetail(tc.input); got != tc.want {
				t.Errorf("escaped decoration = %q, want %q", got, tc.want)
			}
		})
	}
}
