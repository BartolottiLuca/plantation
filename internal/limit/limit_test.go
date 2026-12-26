package limit

import (
	"testing"
	"time"
)

var start = time.Date(2026, time.March, 3, 10, 0, 0, 0, time.UTC)

func TestAllowRefillsUpToTheHourlyNumber(t *testing.T) {
	l := PerHour[string](2)
	first, second := l.Allow("a", start), l.Allow("a", start)
	if !first || !second {
		t.Fatal("the first two should be allowed")
	}
	if l.Ready("a", start) || l.Allow("a", start) {
		t.Fatal("the third within the hour should be refused")
	}
	if !l.Allow("b", start) {
		t.Fatal("one key used up another's")
	}
	if at := start.Add(31 * time.Minute); !l.Ready("a", at) || !l.Allow("a", at) {
		t.Fatal("half an hour refills one token at 2 an hour")
	}
	if l.Allow("a", start.Add(31*time.Minute)) {
		t.Fatal("but not two")
	}
	later := start.Add(10 * time.Hour)
	granted := 0
	for granted < 10 && l.Allow("a", later) {
		granted++
	}
	if granted != 2 {
		t.Fatalf("a long gap should refill to 2, not beyond; granted %d", granted)
	}
	if l.Allow("a", start) {
		t.Fatal("time going backwards must not mint tokens")
	}
}

func TestReadyTakesNothing(t *testing.T) {
	l := PerHour[string](1)
	for range 5 {
		if !l.Ready("a", start) {
			t.Fatal("asking used up the token")
		}
	}
	if len(l.buckets) != 0 {
		t.Error("asking about a key made it a bucket")
	}
}

func TestFullBucketsAreForgotten(t *testing.T) {
	l := PerHour[string](2)
	l.Allow("a", start)
	l.Allow("b", start.Add(2*time.Hour))
	if _, kept := l.buckets["a"]; kept {
		t.Error("a bucket that has refilled is still held")
	}
	l.Allow("a", start.Add(2*time.Hour))
	if _, kept := l.buckets["b"]; !kept {
		t.Error("a bucket that has not refilled was dropped")
	}
}
