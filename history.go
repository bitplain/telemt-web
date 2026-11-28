package main

import (
	"encoding/json"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	trafficHistoryFile    = "traffic-history.json"
	trafficHistoryVersion = 1
	trafficDayLayout      = "2006-01-02"
	trafficMonthLayout    = "2006-01"
)

type trafficTotals struct {
	Total uint64
	Day   *uint64
	Month *uint64
}

type trafficProfileHistory struct {
	ProcessStartedAt int64             `json:"processStartedAt"`
	Raw              uint64            `json:"raw"`
	Total            uint64            `json:"total"`
	Days             map[string]uint64 `json:"days"`
}

type trafficHistoryState struct {
	Version   int                              `json:"version"`
	Since     string                           `json:"since"`
	UpdatedAt time.Time                        `json:"updatedAt"`
	Profiles  map[string]trafficProfileHistory `json:"profiles"`
}

type trafficHistory struct {
	path  string
	mu    sync.RWMutex
	state trafficHistoryState
}

func openTrafficHistory(stateDir string) (*trafficHistory, error) {
	if stateDir == "" {
		return nil, errors.New("Traffic history state directory is missing")
	}
	path := filepath.Join(stateDir, trafficHistoryFile)
	history := &trafficHistory{path: path, state: trafficHistoryState{
		Version:  trafficHistoryVersion,
		Profiles: make(map[string]trafficProfileHistory),
	}}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return history, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return nil, errors.New("Could not safely open traffic history")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("Could not read traffic history")
	}
	var state trafficHistoryState
	if json.Unmarshal(contents, &state) != nil || !state.valid() {
		return nil, errors.New("Traffic history has an invalid snapshot")
	}
	history.state = state
	return history, nil
}

func validTrafficDay(day string) bool {
	value, err := time.Parse(trafficDayLayout, day)
	return err == nil && value.Format(trafficDayLayout) == day
}

func (s trafficHistoryState) valid() bool {
	if s.Version != trafficHistoryVersion || s.UpdatedAt.IsZero() || !validTrafficDay(s.Since) || s.Profiles == nil {
		return false
	}
	lastDay := s.UpdatedAt.Format(trafficDayLayout)
	if s.Since > lastDay {
		return false
	}
	for name, profile := range s.Profiles {
		if name == "" || profile.Days == nil || profile.ProcessStartedAt <= 0 ||
			profile.ProcessStartedAt > s.UpdatedAt.Unix() || profile.Raw > profile.Total {
			return false
		}
		remaining := profile.Total
		for day, count := range profile.Days {
			if !validTrafficDay(day) || day < s.Since || day > lastDay || count > remaining {
				return false
			}
			remaining -= count
		}
	}
	return true
}

func (h *trafficHistory) record(at time.Time, startedAt int64, rows []telemtProfile) error {
	if at.IsZero() || startedAt <= 0 || startedAt > at.Unix() {
		return errors.New("Invalid traffic snapshot timestamp")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if at.Before(h.state.UpdatedAt) {
		return errors.New("Traffic snapshot predates the saved history")
	}

	day := at.Format(trafficDayLayout)
	startedToday := time.Unix(startedAt, 0).In(at.Location()).Format(trafficDayLayout) == day
	next := h.state
	if next.Since == "" {
		next.Since = day
	}
	next.UpdatedAt = at
	next.Profiles = maps.Clone(h.state.Profiles)
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.Name == "" || seen[row.Name] {
			return errors.New("Invalid profile in traffic snapshot")
		}
		seen[row.Name] = true
		profile, known := next.Profiles[row.Name]
		delta := row.TotalOctets
		if !known {
			profile.Days = make(map[string]uint64)
		}
		if known && profile.ProcessStartedAt == startedAt && row.TotalOctets >= profile.Raw {
			delta -= profile.Raw
		}
		if delta > ^uint64(0)-profile.Total {
			return errors.New("Traffic total exceeds the supported range")
		}
		profile.Total += delta
		// A first counter spanning midnight cannot be split into past days.
		if delta != 0 && (known || startedToday) {
			profile.Days = maps.Clone(profile.Days)
			profile.Days[day] += delta
		}
		profile.Raw = row.TotalOctets
		profile.ProcessStartedAt = startedAt
		next.Profiles[row.Name] = profile
	}
	if err := persistTrafficHistory(h.path, next); err != nil {
		return err
	}
	h.state = next
	return nil
}

func (h *trafficHistory) totals(names []string, day, month string) (map[string]trafficTotals, string, time.Time) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	result := make(map[string]trafficTotals, len(names))
	if h.state.Since == "" {
		return result, "", time.Time{}
	}
	since := h.state.Since
	for _, name := range names {
		profile, ok := h.state.Profiles[name]
		if !ok {
			continue
		}
		totals := trafficTotals{Total: profile.Total}
		if day >= since {
			count := profile.Days[day]
			totals.Day = &count
		}
		if month >= since[:len(trafficMonthLayout)] {
			var count uint64
			for date, bytes := range profile.Days {
				if strings.HasPrefix(date, month+"-") {
					count += bytes
				}
			}
			totals.Month = &count
		}
		result[name] = totals
	}
	return result, since, h.state.UpdatedAt
}

func persistTrafficHistory(path string, state trafficHistoryState) error {
	dir := filepath.Dir(path)
	parent, err := os.Open(dir)
	if err != nil {
		return errors.New("Could not open traffic history directory")
	}
	defer parent.Close()
	file, err := os.CreateTemp(dir, ".traffic-history-*.tmp")
	if err != nil {
		return errors.New("Could not create traffic history snapshot")
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if file.Chmod(0o600) != nil || json.NewEncoder(file).Encode(state) != nil || file.Sync() != nil || file.Close() != nil {
		return errors.New("Could not write traffic history snapshot")
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return errors.New("Could not commit traffic history snapshot")
	}
	// Rename commits the snapshot. A directory sync failure cannot undo it.
	if err := parent.Sync(); err != nil {
		log.Print("Could not sync the traffic history directory after commit")
	}
	return nil
}
