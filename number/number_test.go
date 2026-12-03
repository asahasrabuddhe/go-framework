package number_test

import (
	"math"
	"testing"

	"go.laravel.com/number"
)

func TestNumbers(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"Format separates thousands", number.Format(1234567), "1,234,567"},
		{"Format rounds halves away from zero", number.Format(1234.5), "1,235"},
		{"Format keeps decimals", number.Format(-1234.5, 2), "-1,234.50"},
		{"Format below a thousand", number.Format(int64(999)), "999"},
		{"Format keeps every signed digit", number.Format(int64(-9007199254740993), 2), "-9,007,199,254,740,993.00"},
		{"Format keeps every unsigned digit", number.Format(^uint64(0)), "18,446,744,073,709,551,615"},
		{"Format rounds to tens beyond uint64", number.Format(^uint64(0), -1), "18,446,744,073,709,551,620"},
		{"Format drops the sign of what rounds to zero", number.Format(-0.004, 2), "0.00"},
		{"Percentage drops the sign of what rounds to zero", number.Percentage(-0.2), "0%"},
		{"Abbreviate drops the sign of what rounds to zero", number.Abbreviate(-0.04), "0"},
		{"Currency drops the sign of what rounds to zero", number.Currency(-0.004, "USD"), "$0.00"},
		{"Currency with a sign", number.Currency(1999.5, "USD"), "$1,999.50"},
		{"Currency below zero", number.Currency(-5, "usd"), "-$5.00"},
		{"Currency without a sign", number.Currency(1999.5, "CHF"), "1,999.50 CHF"},
		{"Currency without a minor unit", number.Currency(1999.5, "JPY"), "¥2,000"},
		{"Currency without a minor unit or a sign", number.Currency(-1500000, "krw"), "-1,500,000 KRW"},
		{"Cents", number.Cents(int64(199950), "EUR"), "€1,999.50"},
		{"Cents keeps every minor unit", number.Cents(int64(-1<<63), "USD"), "-$92,233,720,368,547,758.08"},
		{"Ordinal keeps unsigned digits", number.Ordinal(uint64(18446744073709551601)), "18446744073709551601st"},
		{"Ordinal keeps the sign", number.Ordinal(-22), "-22nd"},
		{"Cents without a minor unit", number.Cents(int64(1999), "jpy"), "¥1,999"},
		{"FileSize in bytes", number.FileSize(512), "512 B"},
		{"FileSize in kilobytes", number.FileSize(1536), "1.5 KB"},
		{"FileSize in gigabytes", number.FileSize(int64(5 << 30)), "5 GB"},
		{"Abbreviate below a thousand", number.Abbreviate(950), "950"},
		{"Abbreviate millions", number.Abbreviate(1_250_000), "1.3M"},
		{"Percentage", number.Percentage(87.25), "87%"},
		{"Percentage with decimals", number.Percentage(87.25, 1), "87.3%"},
	}
	for _, test := range tests {
		if test.got != test.want {
			t.Errorf("%s: got %q, want %q", test.name, test.got, test.want)
		}
	}
}

func TestRoundingHalvesOfTheDecimalShown(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"Format(1.005, 2)", number.Format(1.005, 2), "1.01"},
		{"Format(2.675, 2)", number.Format(2.675, 2), "2.68"},
		{"Format(0.285, 2)", number.Format(0.285, 2), "0.29"},
		{"Format(1.015, 2)", number.Format(1.015, 2), "1.02"},
		{"Format(-1.005, 2)", number.Format(-1.005, 2), "-1.01"},
		{"Format(1.0049999, 2)", number.Format(1.0049999, 2), "1.00"},
		{"Format(float32(2.675), 2)", number.Format(float32(2.675), 2), "2.68"},
		{"Format(1234.5, -1)", number.Format(1234.5, -1), "1,230"},
		{"Format(1250.0, -2)", number.Format(1250.0, -2), "1,300"},
		{"Format(49.9, -2)", number.Format(49.9, -2), "0"},
		{"Format(1e21, 2)", number.Format(1e21, 2), "1,000,000,000,000,000,000,000.00"},
		{"Format(5e-324, 2)", number.Format(5e-324, 2), "0.00"},
		{"Format(0.1, 20)", number.Format(0.1, 20), "0.10000000000000000000"},
		{`Currency(1.005, "USD")`, number.Currency(1.005, "USD"), "$1.01"},
		{`Currency(2.5, "JPY")`, number.Currency(2.5, "JPY"), "¥3"},
		{"Percentage(0.285, 2)", number.Percentage(0.285, 2), "0.29%"},
		{"Abbreviate(1_050_000)", number.Abbreviate(1_050_000), "1.1M"},
		{"FileSize(0.15)", number.FileSize(0.15), "0.2 B"},
	}
	for _, test := range tests {
		if test.got != test.want {
			t.Errorf("%s = %q, want %q", test.name, test.got, test.want)
		}
	}
}

func TestFormattingNonFiniteNumbers(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{"Format(+Inf)", number.Format(math.Inf(1)), "∞"},
		{"Format(-Inf, 2)", number.Format(math.Inf(-1), 2), "-∞"},
		{"Format(NaN)", number.Format(math.NaN()), "NaN"},
		{`Currency(-Inf, "USD")`, number.Currency(math.Inf(-1), "USD"), "-$∞"},
		{"Percentage(+Inf)", number.Percentage(math.Inf(1)), "∞%"},
		{"Abbreviate(+Inf)", number.Abbreviate(math.Inf(1)), "∞"},
		{"FileSize(NaN)", number.FileSize(math.NaN()), "NaN"},
	}
	for _, test := range tests {
		if test.got != test.want {
			t.Errorf("%s = %q, want %q", test.name, test.got, test.want)
		}
	}
}

func TestOrdinals(t *testing.T) {
	for n, want := range map[int]string{1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 11: "11th", 12: "12th", 13: "13th", 22: "22nd", 101: "101st", 111: "111th"} {
		if got := number.Ordinal(n); got != want {
			t.Errorf("Ordinal(%d) = %q, want %q", n, got, want)
		}
	}
}
