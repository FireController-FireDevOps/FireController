package reviewworkspace

import (
	"context"
	"errors"
	"io"
	"os"
)

// pruneScanPageSize is the existing size of a checkout directory scan page.
const pruneScanPageSize = 64

// pruneScanCursor retains only the unread part of one directory page. Its
// reader must be the same owned directory stream throughout a scan; the
// caller owns that stream and must close it when the scan is discarded.
// Entries are only scan positions, never cached eligibility or custody.
type pruneScanCursor struct {
	read                     func(int) ([]os.DirEntry, error)
	pending                  []os.DirEntry
	terminal                 error
	eligibilityInterruptions int
}

func (s *pruneScanCursor) peek(ctx context.Context) (os.DirEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(s.pending) == 0 && s.terminal == nil {
		s.pending, s.terminal = s.read(pruneScanPageSize)
		if len(s.pending) > pruneScanPageSize {
			s.pending = nil
			s.terminal = errConfiguration
		} else if len(s.pending) == 0 && s.terminal == nil {
			s.terminal = io.ErrNoProgress
		}
	}
	// A stop during a directory read leaves its complete page available to
	// the next pass, without dropping an unexamined position.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(s.pending) == 0 {
		return nil, s.terminal
	}
	return s.pending[0], nil
}

// advance records only that the caller finished examining this position.
// An interrupted caller can leave it pending and recheck eligibility later.
func (s *pruneScanCursor) advance() {
	s.eligibilityInterruptions = 0
	if len(s.pending) != 0 {
		s.pending[0] = nil
		s.pending = s.pending[1:]
	}
}

// Retry an interrupted eligibility check once before yielding its position
// to other candidates. A later sweep must consult eligibility from scratch;
// no result or custody evidence survives this cursor-only decision.
func (s *pruneScanCursor) interruptEligibility() {
	if len(s.pending) == 0 {
		return
	}
	s.eligibilityInterruptions++
	if s.eligibilityInterruptions >= 2 {
		s.advance()
	}
}

// advanceCompletedNegative records a finished, negative eligibility result.
// A positive result remains pending until the caller finishes its existing
// custody and removal checks. Call only after eligibility returned no error.
func (s *pruneScanCursor) advanceCompletedNegative(allowed bool) {
	if !allowed {
		s.advance()
	}
}

// A scheduled owner may hold one stream between passes. Its directory
// identity is checked against the currently opened owned root on every pass;
// neither buffered names nor entry types grant later cleanup authority.
type pruneScanSession struct {
	rootInfo             os.FileInfo
	dir                  *os.File
	cursor               pruneScanCursor
	phase                int // retired trees first, then ordinary checkouts
	restartRetired       bool
	eligibilityRecordErr error // held for the logical sweep, never an eligibility result
}

func (s *pruneScanSession) verifyRoot(root *os.Root) error {
	current, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !current.IsDir() || s.rootInfo != nil && !os.SameFile(s.rootInfo, current) {
		return errConfiguration
	}
	if s.dir != nil {
		retained, err := s.dir.Stat()
		if err != nil {
			return err
		}
		if !os.SameFile(retained, current) {
			return errConfiguration
		}
	}
	s.rootInfo = current
	return nil
}

func (s *pruneScanSession) openPhase(root *os.Root) error {
	if s.dir != nil {
		return nil
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	opened, err := dir.Stat()
	if err != nil || s.rootInfo == nil || !os.SameFile(s.rootInfo, opened) {
		_ = dir.Close()
		if err != nil {
			return err
		}
		return errConfiguration
	}
	s.dir = dir
	s.cursor = pruneScanCursor{read: dir.ReadDir}
	return nil
}

func (s *pruneScanSession) closePhase() {
	if s.dir != nil {
		_ = s.dir.Close()
	}
	s.dir = nil
	s.cursor = pruneScanCursor{}
}

func (s *pruneScanSession) nextPhase() {
	s.closePhase()
	s.phase++
}

func (s *pruneScanSession) close() {
	s.closePhase()
	*s = pruneScanSession{}
}

// Only a bounded pass stopping on its own context can keep an interrupted
// position. A terminal error or a newly retired incomplete tree discards
// the stream; the next scheduled pass starts with retired trees again.
func (s *pruneScanSession) finishPass(ctx context.Context, fatal error) {
	if s.restartRetired || fatal != nil && (ctx.Err() == nil || !errors.Is(fatal, ctx.Err())) {
		s.close()
	}
}

// advanceRecordError records only an explicitly classified record-local
// failure. An unreadable record is not a positive eligibility decision.
func (s *pruneScanSession) advanceRecordError(ctx context.Context, err error) bool {
	_, marked := err.(interface {
		error
		CheckoutEligibilityRecordError()
	})
	if ctx.Err() != nil || !marked {
		return false
	}
	if s.eligibilityRecordErr == nil {
		s.eligibilityRecordErr = err
	}
	s.cursor.advance()
	return true
}

// Keep the scan position on an item-local error, but report it to the caller
// in the error slot that prevents any independent maintenance.
func (s *pruneScanSession) finishPassReport(ctx context.Context, fatal, recordErr error) error {
	s.finishPass(ctx, fatal)
	if recordErr != nil {
		return errors.Join(fatal, recordErr)
	}
	return fatal
}
