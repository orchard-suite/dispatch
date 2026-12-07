package store

import (
	"testing"
	"time"
)

func TestStoredTimesSortAsText(t *testing.T) {
	base := time.Date(2026, 12, 6, 12, 0, 5, 0, time.UTC)
	times := []time.Time{base, base.Add(100 * time.Millisecond), base.Add(120 * time.Millisecond), base.Add(123456789), base.Add(time.Second)}
	for i := 1; i < len(times); i++ {
		if a, b := fmtTime(times[i-1]), fmtTime(times[i]); a >= b {
			t.Errorf("%s does not sort before %s", a, b)
		}
		if got := parseTime(fmtTime(times[i])); !got.Equal(times[i]) {
			t.Errorf("round trip %v, want %v", got, times[i])
		}
	}
	if got := parseTime("2026-12-06T12:00:05.1Z"); !got.Equal(base.Add(100 * time.Millisecond)) {
		t.Errorf("a time stored the old way reads as %v", got)
	}
}
