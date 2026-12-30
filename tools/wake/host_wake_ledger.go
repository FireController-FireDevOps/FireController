package main

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"sync"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

const maxHostWakeClaims = 10000
const maxHostReadyJobsPerClaim = 1024

type hostWakeWork struct {
	Claim    client.HostWakeClaim
	Sequence int64
	Messages int
	Jobs     map[string]int64
}

func (w hostWakeWork) batch() wakeBatch {
	return wakeBatch{messages: w.Messages, jobs: len(w.Jobs), hostSequence: w.Sequence, hostJobs: maps.Clone(w.Jobs)}
}

type hostWakeCheckpoint struct {
	Cursor string
	Claims map[string]hostWakeWork
}

type hostWakeAcknowledgement struct {
	claim client.HostWakeClaim
	batch wakeBatch
}

// hostWakeLedger stores unhandled work and its stream checkpoint together. The
// external delivery and local acknowledgement cannot be one transaction: after
// a crash in that gap only this claim can replay and readiness/inbox state is
// checked again. No jobs are started by this ledger.
type hostWakeLedger struct {
	mu    sync.Mutex
	store *cursorStore
	key   string
	saved hostWakeCheckpoint
	acks  []hostWakeAcknowledgement
	// Only in-process callbacks can outlive an acknowledged claim. Keep
	// their generation and message watermark until this helper exits.
	recent map[string]hostWakeReceipt
}

type hostWakeReceipt struct {
	claim           client.HostWakeClaim
	messagesThrough int64
}

func openHostWakeLedger(s *cursorStore, key string) (*hostWakeLedger, error) {
	if s.loadErr != nil {
		return nil, s.loadErr
	}
	raw := s.get(key)
	state := hostWakeCheckpoint{Cursor: raw}
	if strings.HasPrefix(raw, "{") {
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			return nil, err
		}
	}
	if state.Claims == nil {
		state.Claims = map[string]hostWakeWork{}
	}
	return &hostWakeLedger{store: s, key: key, saved: state, recent: map[string]hostWakeReceipt{}}, nil
}

func (l *hostWakeLedger) snapshot() hostWakeCheckpoint {
	l.mu.Lock()
	defer l.mu.Unlock()
	return hostWakeCheckpoint{Cursor: l.saved.Cursor, Claims: maps.Clone(l.saved.Claims)}
}

func (l *hostWakeLedger) accept(cursor string, items []client.HostWakeAttentionItem, direct map[string]bool, prefix string) (map[string]hostWakeWork, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.withAcknowledgements()
	for worker := range next.Claims {
		if direct[prefix+worker] {
			delete(next.Claims, worker)
		}
	}
	if cursor != "" {
		next.Cursor = cursor
	}
	delta := map[string]hostWakeWork{}
	for _, item := range items {
		if item.EventType == "job.ready" && item.JobID == "" && item.Sequence > 0 && !direct[prefix+item.WorkerID] {
			return nil, errors.New("host job wake requires a job ID")
		}
		if direct[prefix+item.WorkerID] || item.Sequence <= 0 ||
			(item.EventType != "message.sent" && item.EventType != "worker.resumed" && item.EventType != "job.ready") {
			continue
		}
		claim := client.HostWakeClaim{WorkerID: item.WorkerID, Kind: item.Kind, Target: item.Target, ClaimGeneration: item.ClaimGeneration}
		if previous, ok := l.recent[item.WorkerID]; ok && (previous.claim.ClaimGeneration > claim.ClaimGeneration || previous.claim.ClaimGeneration == claim.ClaimGeneration && previous.claim != claim) {
			continue
		}
		work := next.Claims[item.WorkerID]
		additional := delta[item.WorkerID]
		if work.Claim.ClaimGeneration > claim.ClaimGeneration {
			continue
		}
		if work.Claim != claim {
			if work.Claim.ClaimGeneration == claim.ClaimGeneration {
				continue
			}
			work, additional = hostWakeWork{Claim: claim}, hostWakeWork{}
		}
		additional.Claim = claim
		if item.Sequence <= work.Sequence {
			continue
		}
		if item.EventType != "job.ready" {
			// A resume counts as a message: the wake is dropped when nothing is pending.
			work.Messages++
			additional.Messages++
		} else {
			work.Jobs = maps.Clone(work.Jobs)
			if work.Jobs == nil {
				work.Jobs = map[string]int64{}
			}
			if additional.Jobs == nil {
				additional.Jobs = map[string]int64{}
			}
			work.Jobs[item.JobID], additional.Jobs[item.JobID] = item.Sequence, item.Sequence
			if len(work.Jobs) > maxHostReadyJobsPerClaim {
				return nil, errors.New("pending job hints exceed host wake claim limit")
			}
		}
		work.Sequence, additional.Sequence = item.Sequence, item.Sequence
		next.Claims[item.WorkerID], delta[item.WorkerID] = work, additional
	}
	if len(next.Claims) > maxHostWakeClaims {
		return nil, errors.New("pending host wake claim limit reached")
	}
	if err := l.persist(next); err != nil {
		return nil, err
	}
	for worker, work := range delta {
		if l.recent[worker].claim != work.Claim {
			l.recent[worker] = hostWakeReceipt{claim: work.Claim}
		}
	}
	return delta, nil
}

// Restore job hints after an accepted wake ran out of usage. Preserve the
// current cursor, newer hints and any replacement claim. Delivery still
// checks whether each job is ready for this worker.
func (l *hostWakeLedger) retryJobs(claim client.HostWakeClaim, batch wakeBatch) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.withAcknowledgements()
	if recent, ok := l.recent[claim.WorkerID]; ok && recent.claim != claim {
		return nil
	}
	work, exists := next.Claims[claim.WorkerID]
	if exists && work.Claim != claim {
		return nil
	}
	work.Claim = claim
	work.Sequence = max(work.Sequence, batch.hostSequence)
	work.Jobs = maps.Clone(work.Jobs)
	if work.Jobs == nil {
		work.Jobs = make(map[string]int64)
	}
	for id, seq := range batch.hostJobs {
		work.Jobs[id] = max(seq, work.Jobs[id])
	}
	next.Claims[claim.WorkerID] = work
	if len(work.Jobs) > maxHostReadyJobsPerClaim || len(next.Claims) > maxHostWakeClaims {
		return errors.New("pending job retry exceeds host wake limits")
	}
	return l.persist(next)
}

func (l *hostWakeLedger) acknowledge(claim client.HostWakeClaim, batch wakeBatch) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w, ok := l.saved.Claims[claim.WorkerID]; ok && claim == w.Claim {
		r := l.recent[claim.WorkerID]
		if r.claim != claim {
			r = hostWakeReceipt{claim: claim}
		}
		if batch.messages > 0 {
			if batch.hostSequence <= r.messagesThrough {
				batch.messages = 0
			} else {
				r.messagesThrough = batch.hostSequence
			}
		}
		l.recent[claim.WorkerID] = r
		if batch.messages > 0 || len(batch.hostJobs) > 0 {
			l.acks = append(l.acks, hostWakeAcknowledgement{claim, batch})
		}
	}
	return l.persist(l.withAcknowledgements())
}

func (l *hostWakeLedger) withAcknowledgements() hostWakeCheckpoint {
	next := hostWakeCheckpoint{Cursor: l.saved.Cursor, Claims: maps.Clone(l.saved.Claims)}
	for _, ack := range l.acks {
		work, ok := next.Claims[ack.claim.WorkerID]
		if !ok || work.Claim != ack.claim {
			continue
		}
		work.Messages = max(0, work.Messages-ack.batch.messages)
		if len(ack.batch.hostJobs) != 0 {
			work.Jobs = maps.Clone(work.Jobs)
			for id, seq := range ack.batch.hostJobs {
				if work.Jobs[id] <= seq {
					delete(work.Jobs, id)
				}
			}
		}
		if work.Messages == 0 && len(work.Jobs) == 0 {
			delete(next.Claims, ack.claim.WorkerID)
		} else {
			next.Claims[ack.claim.WorkerID] = work
		}
	}
	return next
}

func (l *hostWakeLedger) persist(next hostWakeCheckpoint) error {
	// Preserve the legacy scalar representation with no pending state.
	raw := next.Cursor
	if len(next.Claims) > 0 {
		data, err := json.Marshal(next)
		if err != nil {
			return err
		}
		raw = string(data)
	}
	if err := l.store.replace(l.key, raw); err != nil {
		return err
	}
	l.saved = next
	l.acks = nil
	return nil
}
