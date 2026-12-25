package admin

import "testing"

func TestPlain(t *testing.T) {
	for text, want := range map[string]bool{
		"Words.": false,
		"| a | b |\n| --- | :-: |\n| `Map<K, V>` | 2 |": false,
		"| a | b |\n| --- | --- |\n| one<br>two | 2 |":  true,
		"A[^1].\n\n[^1]: Note.\n[^2]: Other.":           false,
		"A[^1].\r\n\r\n[^1]: Note.\r\n\r\nMore.":        false,
		"A[^1].\n\n[^1]: Note.\n\n    More of it.":      true,
		"> A[^1].\n>\n> [^1]: Note.":                    true,
		"- [ ] todo\n- [x] done":                        false,
		"1. [ ] todo":                                   true,
		"- [link](https://a.example)":                   false,
		"<div>x</div>":                                  true,
	} {
		if got := plain(form{Body: text}); got != want {
			t.Errorf("%q: plain %v", text, got)
		}
	}
}
