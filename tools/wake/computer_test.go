package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

type fakeComputerService struct {
	reports []computers.Report
	at      []time.Time
	answer  func(int) (computers.Order, error)
}

func (f *fakeComputerService) ReportComputer(_ context.Context, report computers.Report) (computers.Order, error) {
	f.reports, f.at = append(f.reports, report), append(f.at, time.Now())
	return f.answer(len(f.reports))
}

type fakeComputer struct {
	take  func() (computerSample, error)
	stall bool
}

func (f *fakeComputer) read() (computerSample, error) { return f.take() }
func (f *fakeComputer) rising() bool                  { return f.stall }

func TestFollowComputer(t *testing.T) {
	var told []string
	old := sendIfWorking
	sendIfWorking = func(_ context.Context, _ *Config, location client.WakeLocation, text string) (bool, error) {
		told = append(told, location.Kind+" "+location.Host+" "+location.Target+" "+text)
		return true, nil
	}
	defer func() { sendIfWorking = old }()
	hits := int64(100)
	sample := func() (computerSample, error) {
		hits += 5
		return computerSample{reading: computers.Reading{Groups: []computers.Group{{Name: "chats"}}}, hits: map[string]int64{"chats": hits}}, nil
	}
	ok := computers.Order{State: computers.OK}
	synctest.Test(t, func(t *testing.T) {
		root, stop := context.WithCancel(t.Context())
		service := &fakeComputerService{}
		service.answer = func(n int) (computers.Order, error) {
			switch n {
			case 1:
				return computers.Order{State: computers.Tight, Asks: []computers.Ask{{ID: "1", ChatKind: "claude", ChatID: "chat", Text: "slow down"}}}, nil
			case 2:
				return computers.Order{}, errors.New("no route")
			case 4:
				return computers.Order{}, &client.Error{Status: http.StatusNotFound}
			case 5:
				stop()
			}
			return ok, nil
		}
		followComputer(root, root, &Config{Host: "desk"}, "project", service, &fakeComputer{take: sample})
		if len(service.reports) != 6 || !service.reports[5].Stopping || service.reports[4].Stopping {
			t.Fatalf("%d reports, want five and a goodbye", len(service.reports))
		}
		for i, want := range []time.Duration{computerEveryTight, computerEvery, computerEvery, 5 * time.Minute, 0} {
			if got := service.at[i+1].Sub(service.at[i]); got != want {
				t.Errorf("wait %d is %s, want %s", i, got, want)
			}
		}
		// An answer is kept until a report gets through, and sent once.
		for i, want := range []int{0, 1, 1, 0, 0} {
			if got := len(service.reports[i].Answers); got != want {
				t.Errorf("report %d has %d answers, want %d", i, got, want)
			}
		}
		for i, want := range []int64{0, 5, 10, 5, 10} {
			if got := service.reports[i].Reading.Groups[0].LimitHits; got != want {
				t.Errorf("report %d counts %d limit hits, want %d", i, got, want)
			}
		}
	})
	if len(told) != 1 || told[0] != "claude desk chat slow down" {
		t.Fatal(told)
	}

	// A rising stall brings the next reading forward, but not to an old server.
	synctest.Test(t, func(t *testing.T) {
		root, stop := context.WithCancel(t.Context())
		service := &fakeComputerService{}
		service.answer = func(n int) (computers.Order, error) {
			switch n {
			case 2:
				return computers.Order{}, &client.Error{Status: http.StatusNotFound}
			case 3:
				stop()
			}
			return ok, nil
		}
		followComputer(root, root, &Config{Host: "desk"}, "project", service, &fakeComputer{take: sample, stall: true})
		if first, second := service.at[1].Sub(service.at[0]), service.at[2].Sub(service.at[1]); first != computerEveryTight || second != 5*time.Minute {
			t.Errorf("waited %s and %s", first, second)
		}
	})

	// Losing one project is not a goodbye, and a system without readings stops.
	project, cancel := context.WithCancel(t.Context())
	service := &fakeComputerService{answer: func(int) (computers.Order, error) { cancel(); return ok, nil }}
	followComputer(t.Context(), project, &Config{Host: "desk"}, "project", service, &fakeComputer{take: sample})
	if len(service.reports) != 1 {
		t.Fatal(service.reports)
	}
	followComputer(t.Context(), t.Context(), &Config{Host: "desk"}, "project", service, &fakeComputer{take: func() (computerSample, error) { return computerSample{}, errNoReading }})
}

func TestFailedReportIgnoresRisingPressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if !waitForReading(t.Context(), computerEvery, &fakeComputer{stall: true}, nil, false) || time.Since(start) != computerEvery {
			t.Fatal("failed report retried early")
		}
	})
}

func TestPassOnAsksBoundsActivityWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		if err := activity.Lock(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer activity.Unlock()
		start := time.Now()
		got := passOnAsks(t.Context(), &Config{}, []computers.Ask{{ID: "ask"}})
		if got == nil || len(got) != 0 || time.Since(start) != 20*time.Second {
			t.Fatalf("lock wait %v, answers %#v", time.Since(start), got)
		}
	})
}

func TestPressureAnswersOnlySettleKnownOrUncertainDelivery(t *testing.T) {
	old := sendIfWorking
	defer func() { sendIfWorking = old }()
	sendIfWorking = func(_ context.Context, _ *Config, location client.WakeLocation, _ string) (bool, error) {
		switch location.Target {
		case "refused":
			return false, errors.New("dial refused")
		case "unknown":
			return false, errSteerUnknown
		case "handshake":
			return false, errBeforeMessage
		case "reply":
			return false, errors.New("interrupted reply")
		case "idle":
			return false, nil
		default:
			return true, nil
		}
	}
	asks := []computers.Ask{}
	for _, id := range []string{"refused", "unknown", "idle", "sent"} {
		asks = append(asks, computers.Ask{ID: id, ChatID: id, ChatKind: "codex"})
	}
	asks = append(asks, computers.Ask{ID: "handshake", ChatID: "handshake", ChatKind: "claude"}, computers.Ask{ID: "reply", ChatID: "reply", ChatKind: "claude"})
	got := passOnAsks(t.Context(), &Config{}, asks)
	if len(got) != 4 || got[3].ID != "reply" || got[3].Told || got[0].ID != "unknown" || got[0].Told || got[1].ID != "idle" || got[1].Told || got[2].ID != "sent" || !got[2].Told {
		t.Fatal(got)
	}
}
