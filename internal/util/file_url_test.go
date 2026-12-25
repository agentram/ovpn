package util

import (
	"net/url"
	"testing"
)

func TestFileURLSeparatesWindowsDriveFromAuthority(t *testing.T) {
	for _, test := range []struct {
		path    string
		windows bool
		want    string
	}{
		{`C:\Desk state # %\xraykeeper.db`, true, `file:///C:/Desk%20state%20%23%20%25/xraykeeper.db`},
		{`/tmp/Desk state # %/xraykeeper.db`, false, `file:///tmp/Desk%20state%20%23%20%25/xraykeeper.db`},
		{`/tmp/a\b/xraykeeper.db`, false, `file:///tmp/a%5Cb/xraykeeper.db`},
		{`\\node\share\xraykeeper.db`, true, `file:////node/share/xraykeeper.db`},
	} {
		u := fileURL(test.path, test.windows)
		if u.String() != test.want {
			t.Fatalf("wrong file URI: %s", u.String())
		}
		parsed, err := url.Parse(u.String())
		if err != nil || parsed.Host != "" || parsed.Scheme != "file" {
			t.Fatal("filesystem path escaped into URI authority", err)
		}
	}
}
