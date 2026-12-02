package main

import (
	"encoding/json"
	"fmt"
)

// Poll intervals in seconds.
const (
	defaultPollSeconds  = 60
	minPollSeconds      = 30
	maxPollSeconds      = 3600
	defaultEventSeconds = 5
	minEventSeconds     = 3
	maxEventSeconds     = 60
)

// config is the plugin configuration: only intervals, no secrets (the
// account and its token are handled by "Gerät hinzufügen").
type config struct {
	PollSeconds  int `json:"poll_seconds"`  // devices, battery, state
	EventSeconds int `json:"event_seconds"` // motion and doorbell events
}

func parseConfig(raw json.RawMessage) (config, error) {
	c := config{PollSeconds: defaultPollSeconds, EventSeconds: defaultEventSeconds}
	if len(raw) == 0 || string(raw) == "null" {
		return c, nil
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return config{PollSeconds: defaultPollSeconds, EventSeconds: defaultEventSeconds}, fmt.Errorf("configuration is not valid: %w", err)
	}
	if c.PollSeconds == 0 {
		c.PollSeconds = defaultPollSeconds
	}
	if c.EventSeconds == 0 {
		c.EventSeconds = defaultEventSeconds
	}
	if c.PollSeconds < minPollSeconds || c.PollSeconds > maxPollSeconds {
		return config{PollSeconds: defaultPollSeconds, EventSeconds: defaultEventSeconds},
			fmt.Errorf("poll_seconds must be %d–%d", minPollSeconds, maxPollSeconds)
	}
	if c.EventSeconds < minEventSeconds || c.EventSeconds > maxEventSeconds {
		return config{PollSeconds: defaultPollSeconds, EventSeconds: defaultEventSeconds},
			fmt.Errorf("event_seconds must be %d–%d", minEventSeconds, maxEventSeconds)
	}
	return c, nil
}
