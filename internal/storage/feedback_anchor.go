package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"aidrop/internal/htmlprojection"
	"aidrop/internal/mdview"
)

type FeedbackAnchorType string

const (
	FeedbackRevisionOnly     FeedbackAnchorType = "revision_only"
	FeedbackLiveHint         FeedbackAnchorType = "live_hint"
	FeedbackStoredProjection FeedbackAnchorType = "stored_projection"
	FeedbackMarkdownSource   FeedbackAnchorType = "markdown_source"
	FeedbackMarkdownRendered FeedbackAnchorType = "markdown_rendered"
)

type FeedbackVerification string

const (
	FeedbackUnverified         FeedbackVerification = "unverified"
	FeedbackVerifiedSource     FeedbackVerification = "verified_source"
	FeedbackVerifiedProjection FeedbackVerification = "verified_rendered_projection"
)

// FeedbackAnchor is captured intent. Verification and source contributions
// belong only to FeedbackContext, which the server builds on creation.
type FeedbackAnchor struct {
	Type             FeedbackAnchorType        `json:"type"`
	LiveHint         *FeedbackLiveObservation  `json:"live_hint,omitempty"`
	StoredProjection *FeedbackStoredSelection  `json:"stored_projection,omitempty"`
	MarkdownSource   *mdview.SourceSelection   `json:"markdown_source,omitempty"`
	MarkdownRendered *mdview.RenderedSelection `json:"markdown_rendered,omitempty"`
}

type FeedbackLiveObservation struct {
	Quote   string `json:"quote"`
	Path    string `json:"path,omitempty"`
	DOMHint string `json:"dom_hint,omitempty"`
}

// FeedbackStoredSelection describes a candidate range in one retained file's
// stored projection. AID-26.15 owns authoritative validation of this input.
type FeedbackStoredSelection struct {
	FilePath       string `json:"file_path"`
	FileSHA256     string `json:"file_sha256"`
	MappingVersion string `json:"mapping_version"`
	Units          string `json:"units"`
	Start          int    `json:"start"`
	End            int    `json:"end"`
	Quote          string `json:"quote"`
}

type FeedbackContext struct {
	Anchor             FeedbackAnchor       `json:"anchor"`
	VerificationStatus FeedbackVerification `json:"verification_status"`
	LivePageVerified   bool                 `json:"live_page_verified"`
	Contributions      []mdview.ByteRange   `json:"contributions,omitempty"`
}

const maxFeedbackAnchorTextBytes = 2 << 10

func (a FeedbackAnchor) validate() error {
	forms := 0
	for _, present := range []bool{a.LiveHint != nil, a.StoredProjection != nil, a.MarkdownSource != nil, a.MarkdownRendered != nil} {
		if present {
			forms++
		}
	}
	if forms == 0 && a.Type == FeedbackRevisionOnly {
		return nil
	}
	if forms != 1 {
		return fmt.Errorf("%w: anchor must contain exactly the fields for its type", ErrInvalidFeedback)
	}
	switch a.Type {
	case FeedbackLiveHint:
		if hint := a.LiveHint; hint != nil && strings.TrimSpace(hint.Quote) != "" && validAnchorText(hint.Quote, hint.Path, hint.DOMHint) {
			return nil
		}
	case FeedbackStoredProjection:
		if selection := a.StoredProjection; selection != nil && validHTMLPath(selection.FilePath) &&
			validSHA256(selection.FileSHA256) && selection.MappingVersion == htmlprojection.Version && selection.Units == htmlprojection.Units &&
			selection.Start >= 0 && selection.End > selection.Start && selection.MappingVersion != "" &&
			selection.Units != "" && selection.Quote != "" &&
			validAnchorText(selection.FilePath, selection.MappingVersion, selection.Units, selection.Quote) {
			return nil
		}
	case FeedbackMarkdownSource:
		if selection := a.MarkdownSource; selection != nil && selection.Version == mdview.SourceVersion &&
			validMarkdownOrigin(selection.Origin) && selection.StartByte >= 0 && selection.EndByte > selection.StartByte &&
			selection.Quote != "" && validAnchorText(selection.Quote) {
			return nil
		}
	case FeedbackMarkdownRendered:
		if selection := a.MarkdownRendered; selection != nil && selection.Version == mdview.RenderedVersion &&
			validMarkdownOrigin(selection.Origin) && selection.Block > 0 && selection.StartUTF16 >= 0 && selection.EndUTF16 > selection.StartUTF16 &&
			selection.Quote != "" && validAnchorText(selection.Quote) {
			return nil
		}
	}
	return fmt.Errorf("%w: malformed anchor fields", ErrInvalidFeedback)
}

func validMarkdownOrigin(origin mdview.Origin) bool {
	return ValidRevisionID(origin.ArtifactID) && ValidRevisionID(origin.RevisionID) && validSHA256(origin.SourceSHA256)
}

func validAnchorText(values ...string) bool {
	total := 0
	for _, value := range values {
		total += len(value)
		if total > maxFeedbackAnchorTextBytes || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return false
		}
	}
	return true
}

func (r *Repository) validateFeedbackAnchor(ref FeedbackArtifact, record metadataRecord, anchor FeedbackAnchor) (FeedbackContext, error) {
	feedbackContext := FeedbackContext{Anchor: anchor, VerificationStatus: FeedbackUnverified}
	switch anchor.Type {
	case FeedbackRevisionOnly:
		return feedbackContext, nil
	case FeedbackLiveHint, FeedbackStoredProjection:
		if record.Format != FormatHTML && record.Format != FormatZIP {
			return FeedbackContext{}, fmt.Errorf("%w: HTML context requires an HTML or ZIP revision", ErrInvalidFeedback)
		}
		if anchor.Type == FeedbackStoredProjection {
			selection := anchor.StoredProjection
			if selection == nil {
				return FeedbackContext{}, fmt.Errorf("%w: stored projection selection is required", ErrInvalidFeedback)
			}
			verified, err := r.validateFeedbackHTMLSelectionLocked(context.Background(), HTMLRevision{
				Project: ref.Project, Artifact: ref.Artifact, ArtifactID: ref.ArtifactID, RevisionID: record.RevisionID,
			}, record, htmlprojection.Selection{
				File: htmlprojection.File{
					ArtifactID: ref.ArtifactID, RevisionID: record.RevisionID,
					Path: selection.FilePath, SHA256: selection.FileSHA256,
				},
				Version: selection.MappingVersion, Units: selection.Units,
				Start: selection.Start, End: selection.End, Quote: selection.Quote,
			})
			if err != nil {
				switch {
				case errors.Is(err, ErrHTMLMetadataLimit):
					return FeedbackContext{}, ErrHTMLMetadataLimit
				case errors.Is(err, htmlprojection.ErrSelection), errors.Is(err, htmlprojection.ErrUnsupported),
					errors.Is(err, htmlprojection.ErrLimit), errors.Is(err, htmlprojection.ErrMalformed),
					errors.Is(err, htmlprojection.ErrEncoding),
					errors.Is(err, ErrNotFound):
					return FeedbackContext{}, fmt.Errorf("%w: stored projection selection is invalid", ErrInvalidFeedback)
				case errors.Is(err, htmlprojection.ErrDigest):
					return FeedbackContext{}, fmt.Errorf("%w: retained HTML content does not match its manifest", ErrHTMLUnavailable)
				case errors.Is(err, context.DeadlineExceeded):
					return FeedbackContext{}, ErrHTMLBusy
				default:
					return FeedbackContext{}, err
				}
			}
			feedbackContext.VerificationStatus = FeedbackVerifiedProjection
			feedbackContext.Contributions = make([]mdview.ByteRange, len(verified.Contributions))
			for i, span := range verified.Contributions {
				feedbackContext.Contributions[i] = mdview.ByteRange{StartByte: span.Start, EndByte: span.End}
			}
			return feedbackContext, nil
		}
		return feedbackContext, nil
	}

	if record.Format != FormatMarkdown {
		return FeedbackContext{}, fmt.Errorf("%w: Markdown context requires a Markdown revision", ErrInvalidFeedback)
	}
	source, err := r.readSourceLocked(ref.Project, ref.Artifact, record)
	if err != nil {
		return FeedbackContext{}, err
	}
	revision := mdview.RevisionRef{ArtifactID: ref.ArtifactID, RevisionID: record.RevisionID}
	if anchor.Type == FeedbackMarkdownSource {
		if _, err := mdview.ValidateSource(revision, source, *anchor.MarkdownSource); err != nil {
			return FeedbackContext{}, fmt.Errorf("%w: Markdown source: %w", ErrInvalidFeedback, err)
		}
		feedbackContext.VerificationStatus = FeedbackVerifiedSource
		return feedbackContext, nil
	}
	projection, err := mdview.BuildProjection(revision, source)
	if err != nil {
		return FeedbackContext{}, fmt.Errorf("%w: Markdown projection: %w", ErrInvalidFeedback, err)
	}
	verified, err := projection.ValidateRendered(*anchor.MarkdownRendered)
	if err != nil {
		return FeedbackContext{}, fmt.Errorf("%w: Markdown rendered range: %w", ErrInvalidFeedback, err)
	}
	feedbackContext.VerificationStatus = FeedbackVerifiedProjection
	feedbackContext.Contributions = verified.Contributions
	return feedbackContext, nil
}

func (c FeedbackContext) valid(artifactID, revisionID string) bool {
	if c.LivePageVerified || c.Anchor.validate() != nil {
		return false
	}
	revision := mdview.RevisionRef{ArtifactID: artifactID, RevisionID: revisionID}
	switch c.Anchor.Type {
	case FeedbackRevisionOnly, FeedbackLiveHint:
		return c.VerificationStatus == FeedbackUnverified && len(c.Contributions) == 0
	case FeedbackStoredProjection:
		if c.VerificationStatus != FeedbackVerifiedProjection || len(c.Contributions) == 0 {
			return false
		}
		end := 0
		for _, span := range c.Contributions {
			if span.StartByte < end || span.EndByte <= span.StartByte {
				return false
			}
			end = span.EndByte
		}
		return true
	case FeedbackMarkdownSource:
		return c.VerificationStatus == FeedbackVerifiedSource && len(c.Contributions) == 0 &&
			c.Anchor.MarkdownSource.Origin.RevisionRef == revision
	case FeedbackMarkdownRendered:
		if c.VerificationStatus != FeedbackVerifiedProjection || c.Anchor.MarkdownRendered.Origin.RevisionRef != revision || len(c.Contributions) == 0 {
			return false
		}
		end := 0
		for _, span := range c.Contributions {
			if span.StartByte < end || span.EndByte <= span.StartByte {
				return false
			}
			end = span.EndByte
		}
		return true
	default:
		return false
	}
}

func (c FeedbackContext) copy() FeedbackContext {
	c.Anchor.LiveHint = copyFeedbackValue(c.Anchor.LiveHint)
	c.Anchor.StoredProjection = copyFeedbackValue(c.Anchor.StoredProjection)
	c.Anchor.MarkdownSource = copyFeedbackValue(c.Anchor.MarkdownSource)
	c.Anchor.MarkdownRendered = copyFeedbackValue(c.Anchor.MarkdownRendered)
	c.Contributions = append([]mdview.ByteRange(nil), c.Contributions...)
	return c
}

func copyFeedbackValue[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}
