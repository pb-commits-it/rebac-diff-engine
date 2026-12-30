package store_test

import (
	"strings"
	"testing"

	"github.com/pb-commits-it/rebac-diff-engine/pkg/store"
)

func TestMemStoreConformance(t *testing.T) {
	s := store.NewMemStore()
	defer func() { _ = s.Close() }()
	store.RunConformanceSuite(t, s)
}

func TestRedactDSN(t *testing.T) {
	cases := []struct {
		in     string
		want   string
		secret string
	}{
		{"postgres://admin:supersecret@127.0.0.1:5432/rebac?sslmode=disable", "postgres://admin:REDACTED@127.0.0.1:5432/rebac?sslmode=disable", "supersecret"},
		{"postgresql://user:p%40ss@localhost/db", "postgresql://user:REDACTED@localhost/db", "p%40ss"},
		{"postgres://app:S3cr#tPw@127.0.0.1:1/db", "postgres://app:REDACTED@127.0.0.1:1/db", "S3cr#tPw"},
		{"postgres://app:S3cr%tPw@127.0.0.1:1/db", "postgres://app:REDACTED@127.0.0.1:1/db", "S3cr%tPw"},
		{"postgres://app:p@ss@word@127.0.0.1:5432/db", "postgres://app:REDACTED@127.0.0.1:5432/db", "ss@word"},
		{"postgres://app@127.0.0.1:1/db?sslmode=disable&password=S3crPw&timeout=1", "postgres://app@127.0.0.1:1/db?sslmode=disable&password=REDACTED&timeout=1", "S3crPw"},
		{"postgres://app:S3crPw@127.0.0.1:notaport/db", "postgres://app:REDACTED@127.0.0.1:notaport/db", "S3crPw"},
		{"host=127.0.0.1 port=5432 user=rebac password=topsecret dbname=rebac", "host=127.0.0.1 port=5432 user=rebac password=REDACTED dbname=rebac", "topsecret"},
		{"/tmp/local.sqlite", "/tmp/local.sqlite", ""},
	}
	for _, tc := range cases {
		got := store.RedactDSN(tc.in)
		if got != tc.want {
			t.Errorf("RedactDSN(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if tc.secret != "" && strings.Contains(got, tc.secret) {
			t.Errorf("RedactDSN(%q) leaked secret %q in %q", tc.in, tc.secret, got)
		}
	}
}
