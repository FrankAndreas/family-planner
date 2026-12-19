// 2017-2022, Teambition. All rights reserved. MIT licence, see LICENSE.
// Our own copy of github.com/teambition/rrule-go v1.8.2 with changes; see README.md.

package rrule

import (
	"errors"
	"math"
	"time"
)

// MAXYEAR
const (
	MAXYEAR = 9999
)

// MaxSteps is the step budget of one iterator (so of one call to All or Between): the number of periods
// (years, months, weeks, days, hours ...) it may walk. Not in upstream, which has no limit: a rule that
// never matches would walk until the year 9999. When the budget is spent the iterator returns ErrTooManySteps.
const MaxSteps = 100000

// MaxDates caps the dates one iterator produces (one call of All or Between), so a dense rule (every minute of every
// hour, with a COUNT in the billions) can't fill the memory before the step budget ends. Not in upstream.
const MaxDates = 1000000

// ErrTooManySteps is returned when an iterator needs more than MaxSteps periods.
var ErrTooManySteps = errors.New("rrule: too many steps")

// Next is a generator of time.Time.
// It returns false of Ok if there is no value to generate, and an error when the step budget is spent.
type Next func() (value time.Time, ok bool, err error)

type timeSlice []time.Time

func (s timeSlice) Len() int           { return len(s) }
func (s timeSlice) Swap(i, j int)      { s[i], s[j] = s[j], s[i] }
func (s timeSlice) Less(i, j int) bool { return s[i].Before(s[j]) }

// Python: MO-SU: 0 - 6
// Golang: SU-SAT 0 - 6
func toPyWeekday(from time.Weekday) int {
	return []int{6, 0, 1, 2, 3, 4, 5}[from]
}

// year -> 1 if leap year, else 0."
func isLeap(year int) int {
	if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
		return 1
	}
	return 0
}

// daysIn returns the number of days in a month for a given year.
func daysIn(m time.Month, year int) int {
	return time.Date(year, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// mod in Python
func pymod(a, b int) int {
	r := a % b
	// If r and b differ in sign, add b to wrap the result to the correct sign.
	if r*b < 0 {
		r += b
	}
	return r
}

// divmod in Python
func divmod(a, b int) (div, mod int) {
	return int(math.Floor(float64(a) / float64(b))), pymod(a, b)
}

func contains(list []int, elem int) bool {
	for _, t := range list {
		if t == elem {
			return true
		}
	}
	return false
}

func timeContains(list []time.Time, elem time.Time) bool {
	for _, t := range list {
		if t.Equal(elem) {
			return true
		}
	}
	return false
}

func repeat(value, count int) []int {
	result := []int{}
	for i := 0; i < count; i++ {
		result = append(result, value)
	}
	return result
}

func concat(slices ...[]int) []int {
	result := []int{}
	for _, item := range slices {
		result = append(result, item...)
	}
	return result
}

func rang(start, end int) []int {
	result := []int{}
	for i := start; i < end; i++ {
		result = append(result, i)
	}
	return result
}

func pySubscript(slice []int, index int) (int, error) {
	if index < 0 {
		index += len(slice)
	}
	if index < 0 || index >= len(slice) {
		return 0, errors.New("index error")
	}
	return slice[index], nil
}

func all(next Next) ([]time.Time, error) {
	result := []time.Time{}
	for {
		v, ok, err := next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return result, nil
		}
		result = append(result, v)
	}
}

func between(next Next, after, before time.Time, inc bool) ([]time.Time, error) {
	result := []time.Time{}
	for {
		v, ok, err := next()
		if err != nil {
			return nil, err
		}
		if !ok || inc && v.After(before) || !inc && !v.Before(before) {
			return result, nil
		}
		if inc && !v.Before(after) || !inc && v.After(after) {
			result = append(result, v)
		}
	}
}

type optInt struct {
	Int     int
	Defined bool
}
