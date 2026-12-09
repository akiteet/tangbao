package parser

import "testing"

func TestWindowsPathLinkDestinations(t *testing.T) {
	cases := []struct {
		name string
		src  string
		kind InlineKind
		want string
	}{
		{
			name: "drive path with dotfile segment",
			src:  `[查看错误总结](C:\Users\tester\.answer-me-with-html\pages\p.html)`,
			kind: Link,
			want: `C:\Users\tester\.answer-me-with-html\pages\p.html`,
		},
		{
			name: "drive path with underscore and hyphen after backslash",
			src:  `[doc](C:\Users\dev\_notes\-draft\report.md)`,
			kind: Link,
			want: `C:\Users\dev\_notes\-draft\report.md`,
		},
		{
			name: "drive path with backslash before paren",
			src:  `[paren](C:\foo\(bar)\baz.html)`,
			kind: Link,
			want: `C:\foo\(bar)\baz.html`,
		},
		{
			name: "drive path with trailing backslash before closing paren",
			src:  `[dir](C:\foo\)`,
			kind: Link,
			want: `C:\foo\`,
		},
		{
			name: "UNC path with dot and underscore",
			src:  `[unc](\\server\.share\a_b.html)`,
			kind: Link,
			want: `\\server\.share\a_b.html`,
		},
		{
			name: "angle bracket drive path with spaces and dotfile",
			src:  `[cfg](<C:\Program Files\.cfg\a.html>)`,
			kind: Link,
			want: `C:\Program Files\.cfg\a.html`,
		},
		{
			name: "angle bracket drive path with trailing backslash",
			src:  `[dir](<C:\Program Files\>)`,
			kind: Link,
			want: `C:\Program Files\`,
		},
		{
			name: "file scheme with backslashes",
			src:  `[file](file://C:\Users\.a\b.html)`,
			kind: Link,
			want: `file://C:\Users\.a\b.html`,
		},
		{
			name: "file triple slash scheme with backslashes",
			src:  `[file](file:///C:\Users\.a\b_c.html)`,
			kind: Link,
			want: `file:///C:\Users\.a\b_c.html`,
		},
		{
			name: "image with windows drive path",
			src:  `![shot](C:\Users\tester\.cache\pic_1.png)`,
			kind: Image,
			want: `C:\Users\tester\.cache\pic_1.png`,
		},
		{
			name: "standard CommonMark escaped underscore",
			src:  `[cm](/bar\_baz)`,
			kind: Link,
			want: `/bar_baz`,
		},
		{
			name: "standard CommonMark escaped closing paren",
			src:  `[cm](https://example.com/a\)b)`,
			kind: Link,
			want: `https://example.com/a)b`,
		},
		{
			name: "standard CommonMark angle bracket escaped gt",
			src:  `[cm](<https://example.com/a\>b>)`,
			kind: Link,
			want: `https://example.com/a>b`,
		},
		{
			name: "standard CommonMark escaped dot in URL",
			src:  `[cm](https://example.com/foo\.bar)`,
			kind: Link,
			want: `https://example.com/foo.bar`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := Parse(tc.src)
			var got string
			found := false
			for _, in := range d.Inlines(1) {
				if in.Kind == tc.kind {
					got = in.Dest
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected %v inline in %q, found none", tc.kind, tc.src)
			}
			if got != tc.want {
				t.Errorf("dest = %q, want %q", got, tc.want)
			}
		})
	}
}
