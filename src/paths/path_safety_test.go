package paths

import "testing"

func TestSafePath(t *testing.T) {
	for _, test := range []struct {
		input string
		want  string
	}{
		{input: "/myadmin/", want: "myadmin"},
		{input: "//admin", want: "admin"},
		{input: "/my//admin", want: "my/admin"},
		{input: "///a//b///", want: "a/b"},
		{input: "", want: ""},
	} {
		got, err := SafePath(test.input)
		if err != nil || got != test.want {
			t.Errorf("SafePath(%q) = %q, %v; want %q, nil", test.input, got, err, test.want)
		}
	}
	for _, input := range []string{"/../admin", "/server/admin/../secret", "....", "/Admin", "/server/admin/<script>"} {
		if got, err := SafePath(input); err == nil {
			t.Errorf("SafePath(%q) = %q, nil; want an error", input, got)
		}
	}
}
