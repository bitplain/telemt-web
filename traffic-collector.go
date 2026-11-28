package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"
)

const (
	trafficInterval = 10 * time.Second
)

func trafficPeriod(requested, layout string, now time.Time) (string, bool) {
	current := now.Format(layout)
	if requested == "" {
		return current, true
	}
	parsed, err := time.ParseInLocation(layout, requested, now.Location())
	return requested, err == nil && parsed.Format(layout) == requested && requested <= current
}

func (c *telemtClient) processStartedAt(ctx context.Context) (int64, error) {
	var info struct {
		StartedAt int64 `json:"process_started_at_epoch_secs"`
	}
	if _, err := c.request(ctx, http.MethodGet, "/v1/system/info", "", nil, &info); err != nil {
		return 0, err
	}
	if info.StartedAt <= 0 {
		return 0, errors.New("Telemt returned no process start time")
	}
	return info.StartedAt, nil
}

func (c *telemtClient) sampleTraffic(ctx context.Context, history *trafficHistory, zone *time.Location) error {
	before, err := c.processStartedAt(ctx)
	if err != nil {
		return err
	}
	rows, err := c.List(ctx)
	if err != nil {
		return err
	}
	at := time.Now().In(zone)
	after, err := c.processStartedAt(ctx)
	if err != nil {
		return err
	}
	if before != after || after > at.Unix() {
		return errors.New("Telemt restarted during the traffic sample")
	}
	return history.record(at, after, rows)
}

func (c *telemtClient) collectTraffic(ctx context.Context, history *trafficHistory, zone *time.Location) {
	ticker := time.NewTicker(trafficInterval)
	defer ticker.Stop()

	failed := false
	for {
		sampleCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		err := c.sampleTraffic(sampleCtx, history, zone)
		cancel()
		if err != nil && !failed && ctx.Err() == nil {
			log.Print("Traffic snapshot unavailable; the last saved counters were retained")
		}
		failed = err != nil

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
