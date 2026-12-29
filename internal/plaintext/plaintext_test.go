package plaintext

import "testing"

func TestStripPreservesAmbiguousDisplayText(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
		links             bool
	}{
		{"escaped label closer", `[name\](target)`, `[name\](target)`, true},
		{"escaped target closer", `[name](target\)`, `[name](target\)`, true},
		{"unescaped label closer", `[name\\](target)`, `name\\`, true},
		{"ordinary link", `[name](target)`, `name`, true},
		{"links disabled", `[name](target)`, `[name](target)`, false},
		{"autolink", `See <https://example.test>`, `See <https://example.test>`, false},
		{"email autolink", `See <person@example.test>`, `See <person@example.test>`, true},
		{"ordinary tags", `<strong>visible</strong> <span class="x">text</span>`, `visible text`, true},
		{"custom tag", `<sample-tag>visible</sample-tag>`, `visible`, true},
		{"escaped first tick", "\\``**keep**`", "\\`**keep**", true},
		{"escaped first of three ticks", "\\```**keep**``", "\\`**keep**", true},
		{"escaped longer run is not shorter closer", "`first \\`` **keep** last`", "first \\`` **keep** last", true},
		{"multiple suffix openers", "\\```**one** \\```**two**``", "\\`**one** \\```**two**", true},
		{"full run closer ignores escape inside span", "``before \\`` **outside**", "before \\ outside", true},
		{"escaped singleton and hidden comment", "\\` before <!-- hidden --> next `", "\\` before  next `", true},
		{"literal URL in code", "`<https://example.test>`", `<https://example.test>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Strip(tc.input, tc.links); got != tc.want {
				t.Fatalf("Strip(%q, %v) = %q, want %q", tc.input, tc.links, got, tc.want)
			}
		})
	}
}
