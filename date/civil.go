package date

import (
	"context"
	"database/sql/driver"
	"fmt"
	"time"
)

// Date represents a calendar day without a time of day or time zone, such as an
// invoice due date or a user's birthday:
//
//	type Invoice struct {
//		ID    int64     `json:"id"`
//		DueOn date.Date `json:"due_on"`
//	}
//
// Date scans from and writes to SQL DATE columns (use *Date for nullable
// columns), and encodes to JSON and text in YYYY-MM-DD format so form inputs
// and route parameters decode into it automatically. Compare dates with ==,
// [Date.Before], and [Date.After].
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

// Of extracts the calendar [Date] of t in t's location. For a date in another
// time zone, convert t first with Of(t.In(loc)).
func Of(t time.Time) Date {
	year, month, day := t.Date()

	return Date{year, month, day}
}

// Parse parses a calendar date formatted as YYYY-MM-DD (such as "2026-10-05")
// and returns an error if s does not match that format.
func Parse(s string) (Date, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return Date{}, fmt.Errorf("date: %q isn't a date written as 2026-10-05", s)
	}

	return Of(t), nil
}

// IsZero reports whether d is the zero value Date{}.
func (d Date) IsZero() bool {
	return d == Date{}
}

// String formats d in ISO 8601 date format (YYYY-MM-DD), such as "2026-10-05".
func (d Date) String() string {
	return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day)
}

// Format formats d using a [time.Time.Format] layout such as "January 2, 2006".
// Any time-of-day components in the layout format as midnight UTC.
func (d Date) Format(layout string) string {
	return d.In(time.UTC).Format(layout)
}

// In returns midnight (00:00:00) on date d in the given [time.Location].
func (d Date) In(loc *time.Location) time.Time {
	return time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, loc)
}

// Weekday returns the day of the week on which d falls.
func (d Date) Weekday() time.Weekday {
	return d.In(time.UTC).Weekday()
}

// AddDays returns the [Date] that is n days after d, or earlier when n is
// negative.
func (d Date) AddDays(n int) Date {
	return Of(d.In(time.UTC).AddDate(0, 0, n))
}

// AddMonths returns the [Date] that is months calendar months after d (or
// earlier when negative), clamping overflowing days like [AddMonths]. For
// example, adding 1 month to January 31 returns February 28.
func (d Date) AddMonths(months int) Date {
	return Of(AddMonths(d.In(time.UTC), months))
}

// AddYears returns the [Date] that is years calendar years after d (or earlier
// when negative), clamping February 29 to February 28 in non-leap years.
func (d Date) AddYears(years int) Date {
	return d.AddMonths(12 * years)
}

// DaysUntil returns the number of calendar days from d to other, returning a
// negative count when other is earlier than d.
func (d Date) DaysUntil(other Date) int {
	return datesBetween(d.In(time.UTC), other.In(time.UTC))
}

// ForHumans describes how far in the past or future d is relative to [Today],
// expressed in the largest whole unit, such as "today", "in 3 days",
// "2 weeks ago", or "in 1 month". To compare against a user's local day, use
// [TodayIn] and [Date.DaysUntil] instead. ForHumans panics if ctx does not
// carry an application scope.
func (d Date) ForHumans(ctx context.Context) string {
	return relative(d.In(time.UTC), Today(ctx).In(time.UTC), "today", false)
}

// CompactForHumans formats the relative date like [Date.ForHumans] using
// abbreviated unit suffixes such as "in 3d" or "2w ago", keeping "today"
// unchanged. CompactForHumans panics if ctx does not carry an application
// scope.
func (d Date) CompactForHumans(ctx context.Context) string {
	return relative(d.In(time.UTC), Today(ctx).In(time.UTC), "today", true)
}

// Before reports whether d is chronologically earlier than other.
func (d Date) Before(other Date) bool {
	return d.In(time.UTC).Before(other.In(time.UTC))
}

// After reports whether d is chronologically later than other.
func (d Date) After(other Date) bool {
	return other.Before(d)
}

// MarshalText encodes d as UTF-8 text in YYYY-MM-DD format.
func (d Date) MarshalText() ([]byte, error) {
	return []byte(d.String()), nil
}

// UnmarshalText parses a YYYY-MM-DD date string into d and returns an error if
// text is not a valid date. It reads 0000-00-00, which [Date.MarshalText]
// writes for the zero Date, as the zero Date.
func (d *Date) UnmarshalText(text []byte) error {
	if string(text) == (Date{}).String() {
		*d = Date{}
		return nil
	}
	parsed, err := Parse(string(text))
	if err != nil {
		return err
	}
	*d = parsed

	return nil
}

// Value implements [driver.Valuer] by returning d formatted as YYYY-MM-DD.
func (d Date) Value() (driver.Value, error) {
	return d.String(), nil
}

// Scan implements [database/sql.Scanner], reading a [time.Time], string, or
// byte slice from a SQL DATE column. Scan returns an error for NULL values or
// unsupported types; scan nullable columns into a *Date instead.
func (d *Date) Scan(src any) error {
	switch src := src.(type) {
	case time.Time:
		*d = Of(src)
		return nil
	case string:
		return d.scanText(src)
	case []byte:
		return d.scanText(string(src))
	case nil:
		return fmt.Errorf("date: the column is NULL, which a date.Date can't hold: declare the field as a *date.Date")
	}

	return fmt.Errorf("date: a date column holds a time or text, but this one holds a %T", src)
}

// scanText reads text that starts with a date, as SQLite stores a date
// that a time.Time wrote, such as 2026-10-05 00:00:00.
func (d *Date) scanText(text string) error {
	if len(text) > len(time.DateOnly) {
		text = text[:len(time.DateOnly)]
	}

	return d.UnmarshalText([]byte(text))
}
