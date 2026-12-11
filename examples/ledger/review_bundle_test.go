package ledger

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"io"
	"os"
	"testing"
	_ "time/tzdata"
)

func readReviewFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func readReviewMembers(t *testing.T, raw []byte) [3][]byte {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	names := [...]string{"export.go", "march.csv", "april.csv"}
	if len(z.File) != len(names) || z.Comment != "" {
		t.Fatal("unexpected archive layout")
	}
	var members [3][]byte
	for i, f := range z.File {
		if f.Name != names[i] || f.Method != zip.Store || f.Comment != "" || len(f.Extra) != 0 {
			t.Fatalf("unexpected member metadata: %+v", f.FileHeader)
		}
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		closeErr := r.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("read %s: %v, close: %v", f.Name, err, closeErr)
		}
		members[i] = data
	}
	return members
}

func TestReviewBundle(t *testing.T) {
	sample := readReviewFixture(t, "testdata/transactions.csv")
	source := readReviewFixture(t, "export.go")
	golden := readReviewFixture(t, "testdata/2026-03.csv")
	var digests [2][sha256.Size]byte
	for i, example := range []bool{false, true} {
		raw, err := BuildReviewBundle(sample, example)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) >= 8192 {
			t.Fatalf("archive is %d bytes", len(raw))
		}
		digests[i] = sha256.Sum256(raw)
		again, err := BuildReviewBundle(sample, example)
		if err != nil || sha256.Sum256(again) != digests[i] {
			t.Fatalf("unstable bundle: %v", err)
		}
		healthy, err := CheckReviewBundle(sample, raw)
		if err != nil || healthy != !example {
			t.Fatalf("example=%v: healthy=%v, err=%v", example, healthy, err)
		}
		members := readReviewMembers(t, raw)
		if string(members[2]) != "date,amount,note\n" {
			t.Fatalf("April is not header-only: %q", members[2])
		}
		_, parseErr := csv.NewReader(bytes.NewReader(members[1])).ReadAll()
		if example {
			want := bytes.Replace(source, []byte(reviewGoodBlock), []byte(reviewBadBlock), 1)
			if !bytes.Equal(members[0], want) || bytes.Equal(want, source) {
				t.Fatal("unexpected A source")
			}
			if parseErr == nil || string(members[1]) != "date,amount,note\n2026-03-01,12.50,coffee, \"large\"\n" {
				t.Fatalf("unexpected A March CSV: %q, parse error: %v", members[1], parseErr)
			}
		} else {
			// The test binary compiles the trusted package source; no ZIP
			// member is passed to a compiler or executed.
			if !bytes.Equal(members[0], source) || !bytes.Equal(members[1], golden) || parseErr != nil {
				t.Fatalf("unexpected B source or March CSV: %q, parse error: %v", members[1], parseErr)
			}
		}
	}
	if digests[0] == digests[1] {
		t.Fatal("A and B have the same digest")
	}
}

func TestReviewBundleRejectsForeignBytes(t *testing.T) {
	sample := readReviewFixture(t, "testdata/transactions.csv")
	raw, err := BuildReviewBundle(sample, false)
	if err != nil {
		t.Fatal(err)
	}
	wrongSample := bytes.Clone(sample)
	wrongSample[len(wrongSample)-1] = ' '
	if _, err := BuildReviewBundle(wrongSample, false); err == nil {
		t.Fatal("built bundle with wrong sample")
	}
	if healthy, err := CheckReviewBundle(wrongSample, raw); err == nil || healthy {
		t.Fatalf("wrong sample: healthy=%v, err=%v", healthy, err)
	}
	tampered := bytes.Clone(raw)
	pos := bytes.Index(tampered, []byte("2026-03-01,12.50"))
	if pos < 0 {
		t.Fatal("stored March payload not found")
	}
	tampered[pos] ^= 1
	for _, bad := range [][]byte{nil, []byte("foreign"), tampered, raw[:len(raw)-1], append(bytes.Clone(raw), 0), make([]byte, 8192)} {
		if healthy, err := CheckReviewBundle(sample, bad); err == nil || healthy {
			t.Fatalf("accepted foreign artifact of %d bytes: healthy=%v, err=%v", len(bad), healthy, err)
		}
	}
}
