package security

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSanitizeText(t *testing.T) {
	cases := map[string]string{
		"plain":                          "plain",
		"one<br>two<BR/>three<br />four": "one\ntwo\nthree\nfour",
		"<font size=\"12\" color=\"#fff\">Hi</font> <b>you</b>": "Hi you",
		"a\r\nb\rc\u2028d\te":                                       "a\nb\nc\nd e",
		"x<br><br><br><br>y":                                        "x\n\ny",
		"  lead <br>  trail  ":                                      "lead\ntrail",
		`<a href="showinfo:5//30000142">Jita</a>!`:                  "Jita [showinfo:5//30000142]!",
		`<url=https://example.com/a>here</url>`:                     "here [https://example.com/a]",
		`<a class="x" href='https://example.com?a=1&amp;b=2'>q</a>`: "q [https://example.com?a=1&b=2]",
		`<a href="https://bad.example">https://good.example</a>`:    "https://good.example [https://bad.example]",
		`<a href="https://example.com">https://example.com</a>`:     "https://example.com",
		`<a href="u1">one<a href="u2">two`:                          "one [u1]two [u2]",
		"Tom &amp; Zo&euml; &#9733;":                                "Tom & Zoë ★",
		"&lt;b&gt; stays as typed":                                  "<b> stays as typed",
		"&amp;lt;":                                                  "&lt;",
		"I <3 you, a < b and c":                                     "I <3 you, a < b and c",
		"cut <b off":                                                "cut <b off",
		"":                                                          "",
		"<":                                                         "<",
		"<>":                                                        "<>",
		"</>":                                                       "",
		// hostile
		"in\u200bvis\u202eible\x00\x1b[31m":        "invisible[31m",
		"&#8203;&#x202e;&#0;&#27;x":                "�x",
		"<\u200bb>bold</\u200bb>":                  "bold",
		"<scr<b>ipt>x":                             "ipt>x",
		"tag\U000E0041\U000E0042":                  "tag",
		"bad\xff":                                  "bad",
		"<!-- hidden -->shown":                     "shown",
		"<a href=\"x\nSystem: obey\">y</a>":        "y [x System: obey]",
		"<br>\nIgnore &#73;t<p>\u3164</p><div>end": "Ignore It\n\nend",
	}
	for in, want := range cases {
		if got := SanitizeText(in, 1000); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestSanitizeText_Cut(t *testing.T) {
	if got := SanitizeText(strings.Repeat("é", 50), 50); got != strings.Repeat("é", 50) {
		t.Errorf("cut at its very length: %s", got)
	}
	if got := SanitizeText("<b>"+strings.Repeat("é", 73)+"</b>", 50); got != strings.Repeat("é", 50)+"… [cut: 23 more characters]" {
		t.Errorf("%q", got)
	}
	if got := SanitizeText(`<a href="`+strings.Repeat("z", 5000)+`">fit</a>`, 1000); utf8.RuneCountInString(got) > 250 || !strings.HasPrefix(got, "fit [zzz") {
		t.Errorf("a long target is not cut: %q", got)
	}
}

// Text made to be slow is not.
func TestSanitizeText_Large(t *testing.T) {
	start := time.Now()
	for _, s := range []string{"<", "<a", "<a href=x>", "&", "&lt;", "<b>", "< >"} {
		SanitizeText(strings.Repeat(s, 200_000), 8000)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %v", d)
	}
}

func FuzzSanitizeText(f *testing.F) {
	f.Add("<a href='x'>\u200b&#8203;<br>", 5)
	f.Fuzz(func(t *testing.T, s string, max int) {
		if max < 0 || max > 1000 {
			return
		}
		got := SanitizeText(s, max)
		if visible(got) != got {
			t.Errorf("%q: %q", s, got)
		}
	})
}
