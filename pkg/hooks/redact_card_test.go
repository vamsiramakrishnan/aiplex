package hooks

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// withCheck completes a card number with its last digit.
func withCheck(number string) string {
	for d := range 10 {
		if s := number + fmt.Sprint(d); luhn(s) {
			return s
		}
	}
	return ""
}

func TestCardNumbersAreFoundAsTheyAreWritten(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	cfg := RedactConfig{Rules: []RedactRule{mask("card", "credit_card")}}
	for _, form := range []struct {
		prefixes string
		groups   []int
	}{
		{"4 51 55 2221 2720 2202 30 35 36 38 39 50 6011 62 65 81 82 8600 9704 9792 9860", []int{4, 4, 4, 4}},
		{"4 30 35 36 38 39 50 62 65 9704", []int{4, 4, 4, 4, 3}},
		{"62", []int{6, 13}},
		{"34 37", []int{4, 6, 5}},
		{"34 37", []int{4, 4, 4, 3}},
		{"30 36 38 39", []int{4, 6, 4}},
		{"30 36 38 39", []int{4, 4, 4, 2}},
		{"4", []int{13}},
		{"50 62 67", []int{17}},
		{"50 62 67", []int{18}},
	} {
		for prefix := range strings.FieldsSeq(form.prefixes) {
			length := -len(prefix) - 1
			for _, n := range form.groups {
				length += n
			}
			number := prefix
			for range length {
				number += fmt.Sprint(r.IntN(10))
			}
			number = withCheck(number)
			for _, gap := range []string{"", " ", "-"} {
				written, rest := "", number
				for _, n := range form.groups {
					written, rest = written+gap+rest[:n], rest[n:]
				}
				written = strings.TrimPrefix(written, gap)
				if out, _, _ := RedactText(cfg, "card "+written+"."); out != "card [CREDIT_CARD]." {
					t.Errorf("%s became %q", written, out)
				}
			}
		}
	}
}

// The numbers of logs, tables and catalogues, of which one in ten passes the Luhn check.
func TestOrdinaryNumbersAreNoCards(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	at := func(i int) time.Time { // From 2020 to 2035.
		return time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * 252460811987654)
	}
	cfg := RedactConfig{Rules: []RedactRule{mask("card", "credit_card")}}
	for name, next := range map[string]func(i int) string{
		"time in milliseconds": func(i int) string { return fmt.Sprint(at(i).UnixMilli()) },
		"time in microseconds": func(i int) string { return fmt.Sprint(at(i).UnixMicro()) },
		"time in nanoseconds":  func(i int) string { return fmt.Sprint(at(i).UnixNano()) },
		"two times":            func(i int) string { return fmt.Sprint(at(i).UnixMilli(), " ", at(i+1).UnixMilli()) },
		"date, time, counts": func(i int) string {
			return at(i).Format("2006-01-02 15 04 05 ") + fmt.Sprint(r.IntN(1000), " ", r.IntN(100000))
		},
		"counting":   func(i int) string { return fmt.Sprint(i, i+1, i+2, i+3, i+4, i+5, i+6, i+7, i+8) },
		"years":      func(i int) string { return fmt.Sprint(1950+i%100, 1951+i%100, 1952+i%100, 1953+i%100) },
		"an IMEI":    func(int) string { return withCheck(fmt.Sprintf("35%012d", r.IntN(1e12))) },
		"a barcode":  func(int) string { return withCheck(fmt.Sprintf("59%010d", r.IntN(1e10))) },
		"a SIM card": func(int) string { return withCheck(fmt.Sprintf("8949%014d", r.IntN(1e14))) },
	} {
		for i := range 2000 {
			text := next(i)
			if out, _, _ := RedactText(cfg, text); out != text {
				t.Errorf("%s: %q became %q", name, text, out)
				break
			}
		}
	}
}
