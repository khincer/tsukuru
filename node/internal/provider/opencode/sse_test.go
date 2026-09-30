package opencode

import (
	"bufio"
	"io"
	"reflect"
	"strings"
	"testing"
)

// frames parses in until EOF and returns every delivered frame.
func frames(t *testing.T, in string) []string {
	t.Helper()
	br := bufio.NewReader(strings.NewReader(in))
	var out []string
	for {
		f, err := readFrame(br)
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
}

func TestReadFrame(t *testing.T) {
	big := strings.Repeat("x", maxFrame+1)
	half := strings.Repeat("y", maxFrame/2+1)
	tests := []struct {
		name, in string
		want     []string
	}{
		{"multiline CRLF", "data: a\r\ndata: b\r\n\r\n", []string{"a\nb"}},
		{"multiline LF", "data: a\ndata: b\n\n", []string{"a\nb"}},
		{"one leading space stripped", "data:  a\n\ndata:b\n\n", []string{" a", "b"}},
		{"ignored fields", ": hi\nevent: x\nid: 1\nretry: 5\ndata: a\n\n", []string{"a"}},
		{"blank without data is no frame", "\n\n: only comment\n\ndata: a\n\n", []string{"a"}},
		{"partial frame at EOF dropped", "data: a\n\ndata: b", []string{"a"}},
		{"oversized line skipped, next delivered", "data: " + big + "\n\ndata: ok\n\n", []string{"ok"}},
		{"oversized across lines skipped, next delivered", "data: " + half + "\ndata: " + half + "\n\ndata: ok\n\n", []string{"ok"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := frames(t, tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
