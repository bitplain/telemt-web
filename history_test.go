package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var historyTestMoscow = time.FixedZone("MSK", 3*60*60)

func trafficAt(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2026, month, day, hour, minute, 0, 0, historyTestMoscow)
}

func recordTraffic(t *testing.T, store *trafficHistory, at, started time.Time, octets uint64) {
	t.Helper()
	if err := store.record(at, started.Unix(), []telemtProfile{{Name: "web-1", TotalOctets: octets}}); err != nil {
		t.Fatal(err)
	}
}

func loadTrafficHistory(t *testing.T, dir string) *trafficHistory {
	t.Helper()
	store, err := openTrafficHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func checkTrafficTotals(t *testing.T, store *trafficHistory, day, month string, total, forDay, forMonth uint64) {
	t.Helper()
	rows, _, _ := store.totals([]string{"web-1"}, day, month)
	count, ok := rows["web-1"]
	if !ok || count.Total != total || count.Day == nil || *count.Day != forDay || count.Month == nil || *count.Month != forMonth {
		t.Fatalf("unexpected totals for %s and %s: %+v", day, month, count)
	}
}

func TestTrafficHistoryRetainsCountersAcrossRestarts(t *testing.T) {
	dir := t.TempDir()
	store := loadTrafficHistory(t, dir)
	start := trafficAt(time.November, 30, 22, 0)
	first := trafficAt(time.November, 30, 23, 0)
	recordTraffic(t, store, first, start, 120)
	recordTraffic(t, store, first.Add(time.Minute), start, 150)
	checkTrafficTotals(t, store, "2026-11-30", "2026-11", 150, 150, 150)

	// Reloading the add-on must restore both historical totals and last raw counters.
	store = loadTrafficHistory(t, dir)
	secondDay := trafficAt(time.December, 1, 0, 1)
	recordTraffic(t, store, secondDay, start, 170)
	checkTrafficTotals(t, store, "2026-12-01", "2026-12", 170, 20, 20)

	// Telemt starts with a new counter. Its new traffic is added once.
	newStart := secondDay.Add(time.Minute)
	recordTraffic(t, store, newStart.Add(time.Minute), newStart, 10)
	store = loadTrafficHistory(t, dir)
	recordTraffic(t, store, newStart.Add(2*time.Minute), newStart, 10)
	recordTraffic(t, store, newStart.Add(3*time.Minute), newStart, 15)
	checkTrafficTotals(t, store, "2026-12-01", "2026-12", 185, 35, 35)
	checkTrafficTotals(t, store, "2026-11-30", "2026-11", 185, 150, 150)
	rows, since, last := store.totals([]string{"web-1", "unknown"}, "2026-10-31", "2026-10")
	if since != "2026-11-30" || !last.Equal(newStart.Add(3*time.Minute)) || len(rows) != 1 || rows["web-1"].Day != nil || rows["web-1"].Month != nil {
		t.Fatal("old or unseen traffic was presented as recorded")
	}
	info, err := os.Stat(filepath.Join(dir, trafficHistoryFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("saved counters are not private")
	}
}

func TestTrafficHistoryDoesNotDateUnallocatedBaseline(t *testing.T) {
	store := loadTrafficHistory(t, t.TempDir())
	start := trafficAt(time.November, 27, 8, 0)
	first := trafficAt(time.November, 28, 10, 0)
	recordTraffic(t, store, first, start, 200)
	checkTrafficTotals(t, store, "2026-11-28", "2026-11", 200, 0, 0)
	recordTraffic(t, store, first.Add(time.Minute), start, 217)
	checkTrafficTotals(t, store, "2026-11-28", "2026-11", 217, 17, 17)
	// A reset in the same process also keeps the previous accumulated traffic.
	recordTraffic(t, store, first.Add(2*time.Minute), start, 5)
	checkTrafficTotals(t, store, "2026-11-28", "2026-11", 222, 22, 22)
	rows, _, _ := store.totals([]string{"web-1"}, "2026-11-27", "2026-11")
	if value := rows["web-1"]; value.Day != nil || value.Month == nil || *value.Month != 22 {
		t.Fatal("traffic from before collection was included in a calendar period")
	}
}

func TestTrafficHistoryDoesNotAdvanceAfterWriteFailure(t *testing.T) {
	dir := t.TempDir()
	store := loadTrafficHistory(t, dir)
	start := trafficAt(time.November, 28, 8, 0)
	first := trafficAt(time.November, 28, 10, 0)
	recordTraffic(t, store, first, start, 10)
	path := store.path
	deployed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	store.path = filepath.Join(dir, "missing", trafficHistoryFile)
	second := first.Add(time.Minute)
	if err := store.record(second, start.Unix(), []telemtProfile{{Name: "web-1", TotalOctets: 18}}); err == nil {
		t.Fatal("expected persistence failure")
	}
	checkTrafficTotals(t, store, "2026-11-28", "2026-11", 10, 10, 10)
	unchanged, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(unchanged, deployed) {
		t.Fatal("archive changed on error")
	}
	store.path = path
	recordTraffic(t, store, second, start, 18)
	checkTrafficTotals(t, store, "2026-11-28", "2026-11", 18, 18, 18)
}

func TestTrafficHistoryRejectsCorruptSavedState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, trafficHistoryFile)
	original := []byte(`{"version":1,"since":"2026-11-28","updatedAt":"2026-11-28T10:00:00+03:00","profiles":{"web-1":{"processStartedAt":1,"raw":1,"total":1,"days":{"2026-11-28":1000}}}}`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if store, err := openTrafficHistory(dir); err == nil || store != nil {
		t.Fatal("loaded an inconsistent archive")
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(unchanged, original) {
		t.Fatal("corrupt archive was changed")
	}
}
