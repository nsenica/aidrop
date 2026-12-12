package storage

import (
	"context"
	"errors"

	"aidrop/internal/htmlprojection"
)

const maxHTMLCandidateFiles = 4

type HTMLCandidateStatus string

const (
	HTMLCandidateUnique      HTMLCandidateStatus = "unique"
	HTMLCandidateAmbiguous   HTMLCandidateStatus = "ambiguous"
	HTMLCandidateMissing     HTMLCandidateStatus = "missing"
	HTMLCandidateUnavailable HTMLCandidateStatus = "unavailable"
	HTMLCandidateIncomplete  HTMLCandidateStatus = "incomplete"
)

type HTMLCandidateQuery struct {
	Quote string
	// A non-nil FilePath explicitly limits the query. A live path or DOM hint
	// should never be used to silently narrow the scope of a whole-revision query.
	FilePath *string
}

type HTMLCandidateGap struct {
	Path   string `json:"file_path"`
	Reason string `json:"reason"`
}

type HTMLCandidateResult struct {
	Status        HTMLCandidateStatus                `json:"status"`
	Complete      bool                               `json:"complete"`
	Reason        string                             `json:"reason,omitempty"`
	Matches       []htmlprojection.VerifiedSelection `json:"matches,omitempty"`
	FilesExamined int                                `json:"files_examined"`
	FilesSearched int                                `json:"files_searched"`
	FirstGap      *HTMLCandidateGap                  `json:"first_gap,omitempty"`
	Continuation  *HTMLCandidateContinuation         `json:"-"`
}

// HTMLCandidateContinuation is an in-process checkpoint with the same query,
// scope, version and verified prefix. It is intentionally opaque to transports.
type HTMLCandidateContinuation struct {
	repo           *Repository
	ref            HTMLRevision
	quote          string
	singleFile     bool
	path           string
	next, examined int
	searched       int
	workLimited    bool
	firstGap       *HTMLCandidateGap
	matches        []htmlprojection.VerifiedSelection
}

func (r *Repository) FindHTMLCandidates(ctx context.Context, ref HTMLRevision, query HTMLCandidateQuery) (HTMLCandidateResult, error) {
	if !htmlprojection.ValidQuote(query.Quote) {
		return HTMLCandidateResult{}, htmlprojection.ErrSelection
	}
	state := HTMLCandidateContinuation{repo: r, ref: ref, quote: query.Quote}
	if query.FilePath != nil {
		state.singleFile = true
		state.path = *query.FilePath
		if !validHTMLPath(state.path) {
			return HTMLCandidateResult{}, ErrInvalidSitePath
		}
	}
	return r.scanHTMLCandidates(ctx, state), nil
}

func (r *Repository) ContinueHTMLCandidates(ctx context.Context, continuation *HTMLCandidateContinuation) (HTMLCandidateResult, error) {
	if continuation == nil || continuation.repo != r {
		return HTMLCandidateResult{}, htmlprojection.ErrSelection
	}
	state := *continuation
	state.matches = cloneHTMLMatches(state.matches)
	return r.scanHTMLCandidates(ctx, state), nil
}

func (r *Repository) scanHTMLCandidates(ctx context.Context, state HTMLCandidateContinuation) HTMLCandidateResult {
	work, err := r.openHTMLRevision(ctx, state.ref)
	if err != nil {
		switch {
		case htmlRetryable(err):
			return state.result(HTMLCandidateIncomplete, false, htmlCandidateReason(err), true)
		case errors.Is(err, htmlprojection.ErrLimit):
			return state.result(HTMLCandidateIncomplete, false, "metadata_limit", false)
		default:
			return state.result(HTMLCandidateUnavailable, false, htmlCandidateReason(err), false)
		}
	}
	defer work.close()
	var paths []string
	if state.singleFile {
		paths = []string{state.path}
	} else {
		paths = work.paths()
	}
	stop := min(state.next+maxHTMLCandidateFiles, len(paths))
	for state.next < stop {
		if err := work.ctx.Err(); err != nil {
			return state.result(HTMLCandidateIncomplete, false, htmlCandidateReason(err), true)
		}
		if state.examined <= state.next {
			state.examined = state.next + 1
		}
		path := paths[state.next]
		index, err := work.build(path)
		var matches []htmlprojection.VerifiedSelection
		if err == nil {
			matches, err = index.Match(work.ctx, state.quote)
		}
		state.matches = appendHTMLCandidateMatches(state.matches, matches)
		if len(state.matches) == 2 {
			if err == nil {
				state.searched++
			}
			return state.result(HTMLCandidateAmbiguous, false, "multiple_matches", false)
		}
		if ctxErr := work.ctx.Err(); ctxErr != nil {
			return state.result(HTMLCandidateIncomplete, false, htmlCandidateReason(ctxErr), true)
		}
		if err != nil && !htmlRetryable(err) {
			if state.firstGap == nil {
				state.firstGap = &HTMLCandidateGap{Path: path, Reason: htmlCandidateReason(err)}
			}
			if errors.Is(err, htmlprojection.ErrLimit) {
				state.workLimited = true
			}
			state.next++
			continue
		}
		if err != nil {
			return state.result(HTMLCandidateIncomplete, false, htmlCandidateReason(err), true)
		}
		state.searched++
		state.next++
	}
	if err := work.ctx.Err(); err != nil {
		return state.result(HTMLCandidateIncomplete, false, htmlCandidateReason(err), true)
	}
	switch {
	case state.next < len(paths):
		return state.result(HTMLCandidateIncomplete, false, "file_batch_limit", true)
	case state.firstGap != nil && state.searched == 0 && !state.workLimited:
		return state.result(HTMLCandidateUnavailable, false, state.firstGap.Reason, false)
	case state.workLimited && state.firstGap != nil && state.firstGap.Reason == "file_work_limit":
		return state.result(HTMLCandidateIncomplete, false, "file_work_limit", false)
	case state.workLimited:
		return state.result(HTMLCandidateIncomplete, false, "source_gap", false)
	case state.firstGap != nil:
		return state.result(HTMLCandidateIncomplete, false, "source_gap", false)
	case len(state.matches) == 1:
		return state.result(HTMLCandidateUnique, true, "", false)
	default:
		return state.result(HTMLCandidateMissing, true, "", false)
	}
}

func (s HTMLCandidateContinuation) result(status HTMLCandidateStatus, complete bool, reason string, resume bool) HTMLCandidateResult {
	result := HTMLCandidateResult{
		Status: status, Complete: complete, Reason: reason,
		Matches: cloneHTMLMatches(s.matches), FilesExamined: s.examined, FilesSearched: s.searched,
	}
	if s.firstGap != nil {
		gap := *s.firstGap
		result.FirstGap = &gap
	}
	if resume {
		result.Continuation = &s
	}
	return result
}

func appendHTMLCandidateMatches(existing, incoming []htmlprojection.VerifiedSelection) []htmlprojection.VerifiedSelection {
	if len(incoming) == 0 {
		return existing
	}
	// A deadline continuation retries its current file from the beginning.
	// Keep partial results from that attempt without duplicating them on retry.
	matches := cloneHTMLMatches(existing)
	for _, candidate := range incoming {
		duplicate := false
		for _, current := range matches {
			if current.File == candidate.File && current.Version == candidate.Version && current.Units == candidate.Units &&
				current.Start == candidate.Start && current.End == candidate.End && current.Quote == candidate.Quote {
				duplicate = true
				break
			}
		}
		if !duplicate && len(matches) < 2 {
			matches = append(matches, cloneHTMLMatches([]htmlprojection.VerifiedSelection{candidate})[0])
		}
	}
	return matches
}

// Returned matches and their ranges are writable by callers. A checkpoint
// must retain its own copies of the evidence used to settle the next result.
func cloneHTMLMatches(source []htmlprojection.VerifiedSelection) []htmlprojection.VerifiedSelection {
	if len(source) == 0 {
		return nil
	}
	copyOfMatches := make([]htmlprojection.VerifiedSelection, len(source))
	copy(copyOfMatches, source)
	for i, match := range source {
		copyOfMatches[i].Contributions = append([]htmlprojection.ByteRange(nil), match.Contributions...)
		if match.ExactRawQuote != nil {
			span := *match.ExactRawQuote
			copyOfMatches[i].ExactRawQuote = &span
		}
	}
	return copyOfMatches
}

func htmlRetryable(err error) bool {
	return errors.Is(err, ErrHTMLBusy) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func htmlCandidateReason(err error) string {
	switch {
	case errors.Is(err, ErrHTMLBusy):
		return "work_busy"
	case errors.Is(err, context.Canceled):
		return "work_cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "work_deadline"
	case errors.Is(err, htmlprojection.ErrLimit):
		return "file_work_limit"
	case errors.Is(err, htmlprojection.ErrUnsupported):
		return "unsupported_html"
	case errors.Is(err, htmlprojection.ErrMalformed):
		return "malformed_html"
	case errors.Is(err, htmlprojection.ErrEncoding):
		return "unsupported_encoding"
	case errors.Is(err, htmlprojection.ErrDigest):
		return "digest_mismatch"
	default:
		return "source_unavailable"
	}
}
