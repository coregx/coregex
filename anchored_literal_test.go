package coregex

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestAnchoredLiteralStdlibParity(t *testing.T) {
	tests := []struct {
		pattern string
		inputs  []string
	}{
		{`^foo.*bar$`, []string{"foobar", "foo\nbar", "foo\rbar", "foo\r\nbar", "foo\xffbar", "foobar\n"}},
		{`^foo.+bar$`, []string{"foobar", "foo\nbar", "foo\xffbar", "foo\x80bar", "foo🙂bar", "foo中\n文bar"}},
		{`^.*bar$`, []string{"bar", "\nbar", "a\nbbar", "\x80bar"}},
		{`^/.*[\w-]+\.php$`, []string{"/\n/a.php", "/a.php", "/目录/a.php", "/目录.php", "/\xff-.php"}},
		{`(?s)^foo.*bar$`, []string{"foobar", "foo\nbar", "foo\n\xff\nbar"}},
		{`^foo(?s:.+)bar$`, []string{"foobar", "foo\nbar"}},
		{`(?s)^/.*[\w-]+\.php$`, []string{"/\n/a.php", "/\n.php"}},
		{`^a\n.*\nb$`, []string{"a\n\nb", "a\nx\nb", "a\n\n\nb"}},
		{`^a.*[\s]+b$`, []string{"ab", "a\nb", "a\n\nb", "a\nx\nb", "ax\n\t b", "a\nxb"}},
		{`^a.+[\s]+b$`, []string{"a\nb", "a\n\nb", "a \nb", "ax\n\nb", "aé\nb", "a\xff\nb", "a\x80\nb"}},
		{`(?s)^a.+[\s]+b$`, []string{"a\nb", "a\n\nb", "a\nx\nb"}},
		{`^a.+[a-z]+b$`, []string{"axb", "axyb", "a\nxb", "a界xb", "a\x80xb", "a\xffb"}},
		{`^é.*a$`, []string{"éa", "\xe9a", "é\na"}},
		{`^\x{80}.+\x{ff}$`, []string{"\u0080🙂ÿ", "\x80a\xff", "\u0080ÿ", "\u0080\xffÿ"}},
		{`\A你好.*😀\z`, []string{"你好世界😀", "你好\n😀"}},
		{`^\x{D800}.*a$`, []string{"\xed\xa0\x80a", "�a", "\xffa"}},
		{`^a.*\x{DFFF}$`, []string{"a\xed\xbf\xbf", "a�", "a\xff"}},
		{`^\x{FFFD}.*a$`, []string{"\xffa", "\x80a", "�a", "éa", "\xff\na"}},
		{`^a.*\x{FFFD}$`, []string{"a\xff", "a\x80", "a�", "aé", "a\xe2\x82"}},
		{`(?i)^foo.*bar$`, []string{"FOObar", "fooBAR", "Foo\nBar", "fOoxbAr"}},
		{`^(?i:k).*end$`, []string{"Kend", "Kend", "kend", "kEND"}},
		{`^a.*(?i:é)$`, []string{"aÉ", "aé", "a\xe9"}},
		{`(?i)^é.*ß$`, []string{"Éẞ", "éß", "É\nß"}},
		{`^a.*(?i:foo)bar$`, []string{"afoobar", "aFOObar", "afooBAR"}},
		{`^a.*(?i:[a-z]+)b$`, []string{"aAb", "aKb", "aſb", "a\nAb"}},
		{`(?i)^\x{FFFD}.*a$`, []string{"\xffA", "�a"}},
		{`^a.*[\p{L}]+b$`, []string{"a你好b", "aéb", "a7b", "a\xffb", "a\n字b"}},
		{`^a.*[\x{FFFD}x]+b$`, []string{"a界b", "a�b", "a\xffb", "a\nxb"}},
		{`^a.*[é]+b$`, []string{"aéb", "a\xe9b", "aééb"}},
		{`^a.*[\x80-\xff]+b$`, []string{"aéb", "a你好b", "a\x80b", "a\xe9b"}},
		{`^a.*[^x]+b$`, []string{"a你好b", "a\n\nb", "a\nx\nb", "a\x80b", "axb"}},
		{`^a.+[^x]+b$`, []string{"a你b", "a你好b", "a\nxb", "ax\xffb"}},
		{`^a.*[^\s]+b$`, []string{"a你好b", "a\xffb", "a\nb"}},
		{`(?m)^foo.*bar$`, []string{"x\nfoobar\ny", "foo\nbar", "foobar\nfoo!bar\n", "xfoobar"}},
		{`(?m)^.*bar$`, []string{"x\nfoobar\ny", "a\nbar", "foo\nbar\nbar", "bar\nbaz"}},
		{`(?ms)^foo.*bar$`, []string{"foo\nbar", "x\nfoo\nbar\ny", "foobar\nfoo!bar\n"}},
		{`(?im)^foo.*bar$`, []string{"x\nFOObar\ny", "Foo\nbar", "foobar\nFoO!BAR\n"}},
		{`(?m)\Afoo.*bar$`, []string{"foobar\nx", "x\nfoobar"}},
		{`(?m)^foo.*bar\z`, []string{"x\nfoobar", "foobar\nx"}},
		{`^(foo).*bar$`, []string{"foobar", "foo\nbar", "foo\xffbar"}},
		{`^foo(.*)([\s]+)(bar)$`, []string{"foo \nbar", "foo\nx\nbar", "foo\xff\tbar"}},
		{`^foo.*[a-z]{1,}bar$`, []string{"foobar", "fooxbar", "foo\nxbar", "foo\xffxbar"}},
		{`^foo.{1,}bar$`, []string{"foobar", "foo\nbar", "foo\xffbar", "fooébar"}},
		{`^a.{2,}b$`, []string{"a界b", "a界界b", "a\xff\x80b"}},
		{`^a.*(?i:[ab]+)b$`, []string{"aAb", "aBb", "acb", "a\nAb"}},
		{`^a.*?[\s]+b$`, []string{"a\n\nb", "a\nx\nb"}},
		{`(?i)^a.*b$`, []string{"a" + strings.Repeat("x", 4096) + "界B"}},
	}

	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			re, std := MustCompile(tt.pattern), regexp.MustCompile(tt.pattern)
			for _, input := range tt.inputs {
				checkAnchoredLiteralParity(t, re, std, input, false)
			}
			re.Longest()
			std.Longest()
			for _, input := range tt.inputs {
				checkAnchoredLiteralParity(t, re, std, input, true)
			}
		})
	}
}

func checkAnchoredLiteralParity(t *testing.T, re *Regex, std *regexp.Regexp, input string, longest bool) {
	t.Helper()
	check := func(name string, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s(%q, longest=%t) = %v, stdlib = %v (strategy %s)", name, input, longest, got, want, re.engine.Strategy())
		}
	}
	b := []byte(input)
	check("MatchString", re.MatchString(input), std.MatchString(input))
	check("FindIndex", re.FindIndex(b), std.FindIndex(b))
	check("FindAll", re.FindAll(b, -1), std.FindAll(b, -1))
	check("FindAllStringIndex", re.FindAllStringIndex(input, -1), std.FindAllStringIndex(input, -1))
	check("FindSubmatch", re.FindSubmatch(b), std.FindSubmatch(b))
	check("FindSubmatchIndex", re.FindSubmatchIndex(b), std.FindSubmatchIndex(b))
	check("FindAllSubmatchIndex", re.FindAllSubmatchIndex(b, -1), std.FindAllSubmatchIndex(b, -1))
	check("Count", re.Count(b, -1), len(std.FindAllIndex(b, -1)))
}
