package forecast

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

func TestF49_DateBoundsAndO1WeekdayMath(t *testing.T) {
	t0 := baseTime()

	t.Run("rejects out-of-range observation dates", func(t *testing.T) {
		badDates := []time.Time{
			time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC),
			time.Date(1969, 12, 31, 23, 59, 59, 0, time.UTC),
			time.Date(2100, 1, 2, 0, 0, 0, 0, time.UTC),
		}
		for _, bad := range badDates {
			obs := []Observation{
				{ObservedAt: bad, Value: 0},
				{ObservedAt: t0, Value: 10},
				{ObservedAt: t0.AddDate(0, 0, 1), Value: 20},
			}
			_, err := Run(ProjectInput{
				Method:       MethodSeasonal7Day,
				Observations: obs,
				Target:       Target{UUID: "t1", Value: 100, Direction: DirectionIncrease},
				Seed:         1,
				Simulations:  100,
			})
			if !errors.Is(err, ErrInvalidDateRange) {
				t.Fatalf("date %s: err = %v, want ErrInvalidDateRange", bad, err)
			}
		}
	})

	t.Run("weekdayDurations matches exact day-by-day walk in O(1)", func(t *testing.T) {
		// Compare against a 30-day span with fractional start/end times.
		from := time.Date(2026, 3, 4, 15, 30, 0, 0, time.UTC) // Wednesday 15:30
		to := time.Date(2026, 4, 5, 9, 15, 0, 0, time.UTC)    // Sunday 09:15

		got := weekdayDurations(from, to)
		// Compute naive reference by walking minute-by-minute or day-by-day over 32 days.
		var want [daysPerWeek]float64
		cur := from
		for cur.Before(to) {
			next := time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, time.UTC)
			if next.After(to) {
				next = to
			}
			want[cur.Weekday()] += next.Sub(cur).Hours() / hoursPerDay
			cur = next
		}
		for d := range daysPerWeek {
			if math.Abs(got[d]-want[d]) > 1e-9 {
				t.Fatalf("weekday %v: got %.12f, want %.12f", time.Weekday(d), got[d], want[d])
			}
		}

		// 50-year span must complete almost instantaneously.
		start := time.Now()
		longFrom := time.Date(1975, 1, 1, 6, 0, 0, 0, time.UTC)
		longTo := time.Date(2025, 1, 1, 18, 0, 0, 0, time.UTC)
		longSpans := weekdayDurations(longFrom, longTo)
		elapsed := time.Since(start)
		if elapsed > 20*time.Millisecond {
			t.Fatalf("50-year weekdayDurations took %v, expected O(1) < 20ms", elapsed)
		}
		sum := 0.0
		for _, v := range longSpans {
			sum += v
		}
		wantTotal := longTo.Sub(longFrom).Hours() / hoursPerDay
		if math.Abs(sum-wantTotal) > 1e-6 {
			t.Fatalf("50-year total days = %v, want %v", sum, wantTotal)
		}
	})

	t.Run("seasonal_7_day over 50-year observation span runs fast", func(t *testing.T) {
		obs := []Observation{
			{ObservedAt: time.Date(1975, 1, 1, 0, 0, 0, 0, time.UTC), Value: 0},
			{ObservedAt: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), Value: 50},
			{ObservedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Value: 100},
		}
		start := time.Now()
		res, err := Run(ProjectInput{
			Method:       MethodSeasonal7Day,
			Observations: obs,
			Target:       Target{UUID: "t1", Value: 120, Direction: DirectionIncrease},
			Seed:         42,
			Simulations:  500,
		})
		if err != nil {
			t.Fatalf("seasonal_7_day failed: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
			t.Fatalf("seasonal_7_day over 50 years took %v, expected < 200ms", elapsed)
		}
		if res.InputCount != 3 {
			t.Fatalf("inputCount = %d, want 3", res.InputCount)
		}
	})

	t.Run("RunContext stops promptly on canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := RunContext(ctx, ProjectInput{
			Method:       MethodBayesianLinear,
			Observations: linearObs(t0, 6, 10, 0),
			Target:       Target{UUID: "t1", Value: 100, Direction: DirectionIncrease},
			Seed:         42,
			Simulations:  MaxSimulations,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunContext err = %v, want context.Canceled", err)
		}
	})

	t.Run("RunPlanForecastContext stops promptly on canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := RunPlanForecastContext(ctx, PlanInput{
			AsOf:        t0,
			Simulations: MaxSimulations,
			Parts: []PlanPart{
				{UUID: "a", Required: true, DurationDays: &DurationRange{Min: 5, Mode: 10, Max: 15}},
			},
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunPlanForecastContext err = %v, want context.Canceled", err)
		}
	})
}

func TestF55_PooledPriorRunsIgnoreIdleGap(t *testing.T) {
	jan1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	run1 := linearObs(jan1, 11, 10, 0) // Jan 1..Jan 11: 0 -> 100 (10/day)

	// 50-day idle gap! Run 2 starts March 1 at 0 -> 10 -> 20 (10/day).
	mar1 := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	run2 := linearObs(mar1, 3, 10, 0)

	for _, method := range []string{MethodBayesianLinear, MethodSeasonal7Day, MethodBootstrapRate} {
		t.Run(method, func(t *testing.T) {
			res, err := Run(ProjectInput{
				Method:       method,
				Observations: run2,
				PriorRuns:    [][]Observation{run1},
				Target:       Target{UUID: "t1", Value: 100, Direction: DirectionIncrease},
				Seed:         42,
				Simulations:  500,
			})
			if err != nil {
				t.Fatalf("Run(%s) failed: %v", method, err)
			}
			if res.Status != StatusOK {
				t.Fatalf("status = %q, want ok", res.Status)
			}
			if math.Abs(res.RatePerDay-10) > 1.5 {
				t.Fatalf("ratePerDay = %v, want ~10 (must not be dragged down by 50-day idle gap)", res.RatePerDay)
			}
			if res.Percentiles.P50 == nil {
				t.Fatal("expected non-nil p50")
			}
			wantP50 := mar1.AddDate(0, 0, 10)
			if diff := math.Abs(res.Percentiles.P50.Sub(wantP50).Hours() / 24); diff > 1.5 {
				t.Fatalf("p50 = %s, want within 1.5d of %s", res.Percentiles.P50, wantP50)
			}
		})
	}
}

func TestF56_PlanForecastCarriesPartNeverFraction(t *testing.T) {
	t0 := baseTime()
	deadline := t0.AddDate(0, 0, 30)

	t.Run("partial neverFraction reduces deadlineProbability and increases horizonMissFraction", func(t *testing.T) {
		res, err := RunPlanForecast(PlanInput{
			AsOf:        t0,
			Deadline:    &deadline,
			Seed:        42,
			Simulations: 2000,
			Parts: []PlanPart{
				{
					UUID:          "risky",
					Required:      true,
					DurationDays:  &DurationRange{Min: 8, Mode: 10, Max: 12},
					NeverFraction: 0.5,
				},
			},
		})
		if err != nil {
			t.Fatalf("RunPlanForecast failed: %v", err)
		}
		if res.DeadlineProbability == nil {
			t.Fatal("expected non-nil deadlineProbability")
		}
		if math.Abs(*res.DeadlineProbability-0.5) > 0.05 {
			t.Fatalf("deadlineProbability = %v, want ~0.5", *res.DeadlineProbability)
		}
		if math.Abs(res.HorizonMissFraction-0.5) > 0.05 {
			t.Fatalf("horizonMissFraction = %v, want ~0.5", res.HorizonMissFraction)
		}
	})

	t.Run("stalled part with neverFraction=1 is not missing and yields 0 deadline probability", func(t *testing.T) {
		res, err := RunPlanForecast(PlanInput{
			AsOf:        t0,
			Deadline:    &deadline,
			Seed:        42,
			Simulations: 500,
			Parts: []PlanPart{
				{
					UUID:          "stalled",
					Required:      true,
					NeverFraction: 1.0,
				},
			},
		})
		if err != nil {
			t.Fatalf("RunPlanForecast failed: %v", err)
		}
		if len(res.MissingParts) != 0 {
			t.Fatalf("expected stalled part not in missingParts, got %v", res.MissingParts)
		}
		if res.HorizonMissFraction != 1.0 {
			t.Fatalf("horizonMissFraction = %v, want 1.0", res.HorizonMissFraction)
		}
		if res.DeadlineProbability == nil || *res.DeadlineProbability != 0 {
			t.Fatalf("deadlineProbability = %v, want 0", res.DeadlineProbability)
		}
	})
}

func TestF61_ExtremeValuesRejected(t *testing.T) {
	t0 := baseTime()
	obs := []Observation{
		{ObservedAt: t0, Value: 0},
		{ObservedAt: t0.AddDate(0, 0, 1), Value: 2 * MaxAbsValue},
		{ObservedAt: t0.AddDate(0, 0, 2), Value: 3 * MaxAbsValue},
	}
	if _, err := Run(ProjectInput{
		Observations: obs,
		Target:       Target{UUID: "t1", Value: 100},
		Simulations:  100,
	}); !errors.Is(err, ErrValueOutOfRange) {
		t.Fatalf("extreme observation err = %v, want ErrValueOutOfRange", err)
	}
	if _, err := Run(ProjectInput{
		Observations: linearObs(t0, 4, 1, 0),
		Target:       Target{UUID: "t1", Value: -2 * MaxAbsValue},
		Simulations:  100,
	}); !errors.Is(err, ErrValueOutOfRange) {
		t.Fatalf("extreme target err = %v, want ErrValueOutOfRange", err)
	}
}
