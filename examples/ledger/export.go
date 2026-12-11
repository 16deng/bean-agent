// Package ledger exports the sample ledger's transactions by Shanghai calendar month.
package ledger

import (
	"encoding/csv"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// time.Parse also accepts nonstandard spellings and can normalize invalid
// numeric offsets. Check the wire format before it picks the Shanghai date.
var stamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt]([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](\.[0-9]+)?([Zz]|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

// ExportMonth writes the requested YYYY-MM as date,amount,note CSV in input order.
// Input columns are timestamp (RFC 3339), amount_cents (signed integer), and note.
// All input records are checked before the first output byte is written.
func ExportMonth(dst io.Writer, src io.Reader, month string) error {
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return fmt.Errorf("load ledger time zone: %w", err)
	}
	start, err := time.ParseInLocation("2006-01", month, zone)
	if err != nil {
		return fmt.Errorf("invalid month %q: %w", month, err)
	}
	end := start.AddDate(0, 1, 0)

	r := csv.NewReader(src)
	header, err := r.Read()
	if err != nil {
		return fmt.Errorf("read ledger header: %w", err)
	}
	if !slices.Equal(header, []string{"timestamp", "amount_cents", "note"}) {
		return fmt.Errorf("expected ledger header timestamp,amount_cents,note")
	}

	rows := [][]string{{"date", "amount", "note"}}
	for n := 2; ; n++ {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read record %d: %w", n, err)
		}
		if !utf8.ValidString(row[2]) {
			return fmt.Errorf("record %d note is not UTF-8", n)
		}
		if !stamp.MatchString(row[0]) {
			return fmt.Errorf("record %d has an invalid timestamp", n)
		}
		at, err := time.Parse(time.RFC3339Nano, strings.ToUpper(row[0]))
		if err != nil {
			return fmt.Errorf("record %d timestamp: %w", n, err)
		}
		cents, err := strconv.ParseInt(row[1], 10, 64)
		if err != nil {
			return fmt.Errorf("record %d amount_cents: %w", n, err)
		}
		if !at.Before(start) && at.Before(end) {
			rows = append(rows, []string{at.In(zone).Format(time.DateOnly), formatCents(cents), row[2]})
		}
	}
	if err := csv.NewWriter(dst).WriteAll(rows); err != nil {
		return fmt.Errorf("write monthly CSV: %w", err)
	}
	return nil
}

func formatCents(cents int64) string {
	whole, fraction := cents/100, cents%100
	if cents < 0 {
		// Dividing before negating also supports the minimum int64 amount.
		return fmt.Sprintf("-%d.%02d", -whole, -fraction)
	}
	return fmt.Sprintf("%d.%02d", whole, fraction)
}
