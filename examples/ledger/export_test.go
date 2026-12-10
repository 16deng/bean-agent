package ledger

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"testing"
)

const inputHeader = "timestamp,amount_cents,note\n"

func TestExportMonthExample(t *testing.T) {
	input, err := os.ReadFile("testdata/transactions.csv")
	if err != nil {
		t.Fatal(err)
	}
	march, err := os.ReadFile("testdata/2026-03.csv")
	if err != nil {
		t.Fatal(err)
	}
	for month, want := range map[string]string{"2026-03": string(march), "2026-04": "date,amount,note\n"} {
		t.Run(month, func(t *testing.T) {
			var dst bytes.Buffer
			if err := ExportMonth(&dst, bytes.NewReader(input), month); err != nil {
				t.Fatal(err)
			}
			if dst.String() != want {
				t.Fatalf("got %q, want %q", dst.String(), want)
			}
		})
	}
}

func TestExportMonthBoundaries(t *testing.T) {
	// A leap-year February, with input deliberately out of chronological order.
	src := inputHeader +
		"2024-02-29T15:59:59.999999999Z,-1,\"中文\n备注\"\n" +
		"2024-01-31T15:59:59.999999999Z,1,before\n" +
		"2024-02-01T00:00:00+08:00,200,first\n" +
		"2024-03-01T01:00:00+09:00,1,next\n"
	want := "date,amount,note\n2024-02-29,-0.01,\"中文\n备注\"\n2024-02-01,2.00,first\n"
	var dst bytes.Buffer
	if err := ExportMonth(&dst, strings.NewReader(src), "2024-02"); err != nil {
		t.Fatal(err)
	}
	if dst.String() != want {
		t.Fatalf("got %q, want %q", dst.String(), want)
	}
}

func TestFormatCents(t *testing.T) {
	for cents, want := range map[int64]string{
		0: "0.00", 1: "0.01", -1: "-0.01", -100: "-1.00", 1250: "12.50",
		math.MinInt64: "-92233720368547758.08", math.MaxInt64: "92233720368547758.07",
	} {
		if got := formatCents(cents); got != want {
			t.Errorf("formatCents(%d) = %q, want %q", cents, got, want)
		}
	}
}

func TestExportMonthRejectsInvalidInput(t *testing.T) {
	valid := inputHeader + "2026-03-05T00:00:00Z,123,ok\n"
	for _, tc := range []struct{ name, month, input string }{
		{"bad month", "2026-13", valid},
		{"month missing leading zero", "2026-3", valid},
		{"missing header", "2026-03", ""},
		{"wrong columns", "2026-03", "timestamp,note,amount_cents\n"},
		{"short record", "2026-03", valid + "2026-03-05T00:00:00Z,234\n"},
		{"extra column", "2026-03", valid + "2026-03-05T00:00:00Z,234,a,b\n"},
		{"timestamp without offset", "2026-03", valid + "2026-03-05T00:00:00,10,bad\n"},
		{"invalid note bytes", "2026-03", valid + "2026-03-04T12:00:00Z,10,\xff\n"},
		{"invalid note outside the month", "2026-03", valid + "2026-04-04T12:00:00Z,10,\xff\n"},
		{"invalid offset hour", "2026-03", valid + "2026-03-04T12:00:00+24:00,10,bad\n"},
		{"invalid offset minute", "2026-03", valid + "2026-03-04T12:00:00-08:60,10,bad\n"},
		{"both offset fields invalid", "2026-03", valid + "2026-03-04T12:00:00+24:60,10,bad\n"},
		{"fractional cents", "2026-03", valid + "2026-03-05T00:00:00Z,1.5,bad\n"},
		{"out of range cents", "2026-03", valid + "2026-03-05T00:00:00Z,9223372036854775808,bad\n"},
		{"invalid note quoting", "2026-03", valid + "2026-03-05T00:00:00Z,2,\"bad\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dst bytes.Buffer
			if err := ExportMonth(&dst, strings.NewReader(tc.input), tc.month); err == nil || dst.Len() > 0 {
				t.Fatalf("got error %v and output %q", err, dst.String())
			}
		})
	}
}

type failedIO struct{ err error }

func (f failedIO) Read([]byte) (int, error)  { return 0, f.err }
func (f failedIO) Write([]byte) (int, error) { return 0, f.err }

func TestExportMonthReportsIOErrors(t *testing.T) {
	fault := errors.New("injected I/O error")
	var dst bytes.Buffer
	src := io.MultiReader(strings.NewReader(inputHeader+"2026-03-05T00:00:00Z,1250,ok\n"), failedIO{fault})
	if err := ExportMonth(&dst, src, "2026-03"); !errors.Is(err, fault) || dst.Len() > 0 {
		t.Fatalf("reader error = %v, output = %q", err, dst.String())
	}
	if err := ExportMonth(failedIO{fault}, strings.NewReader(inputHeader), "2026-04"); !errors.Is(err, fault) {
		t.Fatalf("writer error = %v, want %v", err, fault)
	}
}
