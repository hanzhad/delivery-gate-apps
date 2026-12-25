//go:build windows

package install

import (
	"testing"
)

func TestQuoteWinArg(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: `""`},
		{name: "plain", in: "install", want: "install"},
		{name: "trailing backslash", in: `C:\Program Files\App\`, want: `"C:\Program Files\App\\"`},
		{name: "escaped quote and space", in: `a\"b c`, want: `"a\\\"b c"`},
		{name: "simple quote", in: `a"b`, want: `"a\"b"`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := quoteWinArg(tc.in); got != tc.want {
				t.Fatalf("quoteWinArg(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
