package ledger

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/csv"
	"fmt"
	"strings"
)

//go:embed export.go
var reviewExportSource string

//go:embed testdata/transactions.csv
var reviewSample string

const reviewBundleLimit = 8192

const reviewGoodBlock = `	if err := csv.NewWriter(dst).WriteAll(rows); err != nil {
		return fmt.Errorf("write monthly CSV: %w", err)
	}`

const reviewBadBlock = `	for _, row := range rows {
		if _, err := io.WriteString(dst, strings.Join(row, ",")+"\n"); err != nil {
			return fmt.Errorf("write monthly CSV: %w", err)
		}
	}`

// BuildReviewBundle builds the canonical ZIP for the pinned synthetic sample.
// The changes-requested example contains the fixture's intentional CSV defect.
func BuildReviewBundle(sample []byte, changesRequestedExample bool) ([]byte, error) {
	if len(sample) != len(reviewSample) || !bytes.Equal(sample, []byte(reviewSample)) {
		return nil, fmt.Errorf("unrecognized ledger review sample")
	}
	var march, april bytes.Buffer
	if err := ExportMonth(&march, strings.NewReader(reviewSample), "2026-03"); err != nil {
		return nil, fmt.Errorf("export March: %w", err)
	}
	if err := ExportMonth(&april, strings.NewReader(reviewSample), "2026-04"); err != nil {
		return nil, fmt.Errorf("export April: %w", err)
	}

	source, marchCSV := reviewExportSource, march.String()
	if changesRequestedExample {
		if strings.Count(source, reviewGoodBlock) != 1 {
			return nil, fmt.Errorf("ledger review source marker changed")
		}
		source = strings.Replace(source, reviewGoodBlock, reviewBadBlock, 1)
		rows, err := csv.NewReader(strings.NewReader(marchCSV)).ReadAll()
		if err != nil {
			return nil, fmt.Errorf("read reference March CSV: %w", err)
		}
		var unescaped strings.Builder
		for _, row := range rows {
			unescaped.WriteString(strings.Join(row, ","))
			unescaped.WriteByte('\n')
		}
		marchCSV = unescaped.String()
	}

	parts := [...]struct{ name, content string }{
		{"export.go", source},
		{"march.csv", marchCSV},
		{"april.csv", april.String()},
	}
	// With Store, an oversized payload cannot fit even without ZIP headers.
	if len(source)+len(marchCSV)+april.Len() >= reviewBundleLimit {
		return nil, fmt.Errorf("ledger review payload exceeds artifact budget")
	}
	var raw bytes.Buffer
	zw := zip.NewWriter(&raw)
	for _, part := range parts {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: part.name, Method: zip.Store})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write([]byte(part.content)); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	if raw.Len() >= reviewBundleLimit {
		return nil, fmt.Errorf("ledger review archive exceeds artifact budget")
	}
	return raw.Bytes(), nil
}

// CheckReviewBundle recognizes only the two canonical byte sequences. Healthy
// describes the fixture's CSV output, not product acceptance or signing.
func CheckReviewBundle(sample, raw []byte) (healthy bool, err error) {
	if len(raw) == 0 || len(raw) >= reviewBundleLimit {
		return false, fmt.Errorf("invalid ledger review archive size: %d", len(raw))
	}
	for _, example := range []bool{false, true} {
		want, err := BuildReviewBundle(sample, example)
		if err != nil {
			return false, err
		}
		if bytes.Equal(raw, want) {
			return !example, nil
		}
	}
	return false, fmt.Errorf("noncanonical ledger review archive")
}
