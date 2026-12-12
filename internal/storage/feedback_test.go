//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package storage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"

	"aidrop/internal/htmlprojection"
	"aidrop/internal/mdview"
)

func feedbackRef(revision Revision) FeedbackArtifact {
	return FeedbackArtifact{revision.Project, revision.Artifact, revision.ArtifactID}
}

func feedbackInput(revision Revision, op int) FeedbackWrite {
	return FeedbackWrite{ArtifactID: revision.ArtifactID, RevisionID: revision.RevisionID, OperationID: fmt.Sprintf("%032x", op)}
}

func feedbackCreate(revision Revision, op int) CreateFeedbackInput {
	return CreateFeedbackInput{FeedbackWrite: feedbackInput(revision, op), Anchor: FeedbackAnchor{Type: FeedbackRevisionOnly}, Body: "first <comment> 🌍"}
}

func feedbackMarkdown(t *testing.T, r *Repository, artifact string) Revision {
	t.Helper()
	return publishTestRevision(t, r, NewArtifact{Project: "alpha", Artifact: artifact,
		Format: FormatMarkdown, Source: []byte("a **π** z\n")}, false)
}

func requireFeedbackView(t *testing.T, r *Repository, revision Revision, version uint64) *FeedbackView {
	t.Helper()
	view, err := r.ReadFeedback(feedbackRef(revision))
	if err != nil {
		t.Fatal(err)
	}
	if view.Version() != version {
		t.Fatalf("snapshot version = %d, want %d", view.Version(), version)
	}
	return view
}

func TestFeedbackIdentityAndIntentAcrossRestartAndPublication(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	r1 := feedbackMarkdown(t, r, "markdown")
	r2input := NewArtifact{Project: r1.Project, Artifact: r1.Artifact, Format: FormatMarkdown, Source: []byte("replaced")}
	other := feedbackMarkdown(t, r, "other")
	requireFeedbackView(t, r, r1, 0)
	input := feedbackCreate(r1, 1)
	input.FeedbackAuthorInput = FeedbackAuthorInput{AuthorName: " \t", AuthorKind: " ", AuthorID: "\t"}
	origin := mdview.Origin{RevisionRef: mdview.RevisionRef{ArtifactID: r1.ArtifactID, RevisionID: r1.RevisionID}, SourceSHA256: r1.SourceSHA256}
	input.Anchor = FeedbackAnchor{Type: FeedbackMarkdownSource, MarkdownSource: &mdview.SourceSelection{
		Version: mdview.SourceVersion, Origin: origin, ByteRange: mdview.ByteRange{StartByte: 4, EndByte: 6}, Quote: "π",
	}}
	var results [12]FeedbackResult
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			result, err := r.WebFeedback().Create(r1.Project, r1.Artifact, input)
			if err != nil {
				t.Error(err)
			}
			results[i] = result
		})
	}
	wg.Wait()
	first := results[0]
	if !ValidRevisionID(first.AuthorID) || !ValidRevisionID(first.ThreadID) || !ValidRevisionID(first.CommentID) ||
		first.AuthorName != "Anonymous" || first.AuthorKind != "unknown" || first.IdentityStatus != "declared" ||
		first.SubmissionChannel != FeedbackWeb || first.RevisionID != r1.RevisionID ||
		first.Context.VerificationStatus != FeedbackVerifiedSource || first.Context.LivePageVerified ||
		first.Body == nil || *first.Body != input.Body {
		t.Fatalf("initial result = %+v", first)
	}
	for i, result := range results {
		if !reflect.DeepEqual(first, result) {
			t.Fatalf("concurrent retry %d = %+v, want %+v", i, result, first)
		}
	}
	r2 := publishTestRevision(t, r, r2input, true)
	closeTestV2(t, r)
	r = openTestV2(t, dir)
	replies := []struct {
		write   FeedbackWriter
		name    string
		kind    string
		channel FeedbackChannel
	}{
		{r.RESTFeedback(), "顧客 🌍", "human", FeedbackREST},
		{r.ManagementMCPFeedback().Comments(), "Configured agent", "agent", FeedbackManagementMCP},
		// Participant IDs are declared labels. Reusing an existing ID with a
		// different declaration cannot rename earlier comments or grant access.
		{r.WebFeedback(), "Someone else", "unknown", FeedbackWeb},
	}
	for i, item := range replies {
		reply := ReplyFeedbackInput{FeedbackWrite: feedbackInput(r1, i+2), ThreadID: first.ThreadID, Body: "reply"}
		reply.FeedbackAuthorInput = FeedbackAuthorInput{first.AuthorID, item.name, item.kind}
		got, err := item.write.Reply(r1.Project, r1.Artifact, reply)
		if err != nil || got.AuthorID != first.AuthorID || got.AuthorName != item.name || got.AuthorKind != item.kind ||
			got.SubmissionChannel != item.channel || got.IdentityStatus != "declared" ||
			got.RevisionID != r1.RevisionID || !reflect.DeepEqual(got.Context, first.Context) {
			t.Fatalf("reply %d = %+v, %v", i, got, err)
		}
	}
	reply := ReplyFeedbackInput{FeedbackWrite: feedbackInput(r1, 8), ThreadID: first.ThreadID, Body: "wrong revision"}
	reply.RevisionID = r2.RevisionID
	if _, err := r.RESTFeedback().Reply(r1.Project, r1.Artifact, reply); !errors.Is(err, ErrFeedbackUnavailable) {
		t.Fatalf("reply on a different revision = %v", err)
	}
	for _, revision := range []Revision{r2, other} {
		captured := feedbackCreate(revision, 9)
		captured.AuthorID = first.AuthorID
		got, err := r.RESTFeedback().Create(revision.Project, revision.Artifact, captured)
		if err != nil || got.AuthorID != first.AuthorID || got.AuthorName != "Anonymous" || got.AuthorKind != "unknown" {
			t.Fatalf("reused identity = %+v, %v", got, err)
		}
	}
	for name, change := range map[string]func(*CreateFeedbackInput){
		"body":        func(in *CreateFeedbackInput) { in.Body = "changed" },
		"attribution": func(in *CreateFeedbackInput) { in.AuthorID = first.AuthorID },
		"anchor":      func(in *CreateFeedbackInput) { in.Anchor = FeedbackAnchor{Type: FeedbackRevisionOnly} },
		"revision":    func(in *CreateFeedbackInput) { in.RevisionID = strings.Repeat("f", 32) },
	} {
		t.Run(name, func(t *testing.T) {
			changed := input
			change(&changed)
			got, err := r.WebFeedback().Create(r1.Project, r1.Artifact, changed)
			if !errors.Is(err, ErrFeedbackConflict) || strings.Contains(err.Error(), input.Body) || got.Body != nil {
				t.Fatalf("mismatched retry = %+v, %v", got, err)
			}
		})
	}
	if _, err := r.RESTFeedback().Create(r1.Project, r1.Artifact, input); !errors.Is(err, ErrFeedbackConflict) {
		t.Fatalf("changed channel = %v", err)
	}
	reply.FeedbackWrite = feedbackInput(r1, 1)
	reply.ThreadID = strings.Repeat("a", 32)
	if _, err := r.WebFeedback().Reply(r1.Project, r1.Artifact, reply); !errors.Is(err, ErrFeedbackConflict) {
		t.Fatalf("changed action/target = %v", err)
	}
	reply.FeedbackWrite = feedbackInput(r1, 2)
	reply.Body = "reply"
	reply.FeedbackAuthorInput = FeedbackAuthorInput{first.AuthorID, replies[0].name, replies[0].kind}
	if _, err := r.RESTFeedback().Reply(r1.Project, r1.Artifact, reply); !errors.Is(err, ErrFeedbackConflict) {
		t.Fatalf("changed reply target = %v", err)
	}

	input.FeedbackAuthorInput = FeedbackAuthorInput{}
	got, err := r.WebFeedback().Create(r1.Project, r1.Artifact, input)
	if err != nil || !reflect.DeepEqual(first, got) {
		t.Fatalf("blank-equivalent replay after restart and publication = %+v, %v", got, err)
	}
	view := requireFeedbackView(t, r, r1, 5)
	detail, found := view.Comment(first.CommentID)
	if !found || !reflect.DeepEqual(detail, first) {
		t.Fatalf("historical detail = %+v", detail)
	}
	event, found := view.Event(3)
	encoded, err := json.Marshal(event)
	if !found || err != nil || event.AuthorName != "Configured agent" || event.SubmissionChannel != FeedbackManagementMCP ||
		event.IdentityStatus != "declared" || bytes.Contains(encoded, []byte(`"body"`)) ||
		!bytes.Contains(encoded, []byte(`"verification_status":"verified_source"`)) ||
		!bytes.Contains(encoded, []byte(`"author_name":"Configured agent"`)) {
		t.Fatalf("compact event = %s, %v", encoded, err)
	}
}

func TestFeedbackAuthorAndStrictInputs(t *testing.T) {
	r := openTestV2(t, t.TempDir())
	revision := feedbackMarkdown(t, r, "markdown")
	create := feedbackCreate(revision, 1)
	create.AuthorName = strings.Repeat("😀", 128)
	create.AuthorKind = "human"
	got, err := r.RESTFeedback().Create(revision.Project, revision.Artifact, create)
	if err != nil || got.AuthorName != create.AuthorName || got.AuthorKind != "human" || !ValidRevisionID(got.AuthorID) {
		t.Fatalf("partial supplied identity = %+v, %v", got, err)
	}

	for name, author := range map[string]FeedbackAuthorInput{
		"scalars":        {AuthorName: strings.Repeat("x", 129)},
		"bytes":          {AuthorName: strings.Repeat("😀", 129)},
		"invalid UTF-8":  {AuthorName: string([]byte{0xff})},
		"control":        {AuthorName: "a\x00b"},
		"blank too long": {AuthorName: strings.Repeat(" ", 129)},
		"ID chars":       {AuthorID: "abc/def"},
		"ID Unicode":     {AuthorID: "idé"},
		"ID length":      {AuthorID: strings.Repeat("a", 129)},
		"kind":           {AuthorKind: "verified_agent"},
	} {
		t.Run(name, func(t *testing.T) {
			input := feedbackCreate(revision, 2)
			input.FeedbackAuthorInput = author
			if _, err := r.RESTFeedback().Create(revision.Project, revision.Artifact, input); !errors.Is(err, ErrInvalidFeedback) {
				t.Fatalf("invalid author result = %v", err)
			}
		})
	}
	allowed := `{"anchor":{"type":"revision_only"},"body":"hello","author_name":"\ud83c\udf0d","author_id":""}`
	var decoded CreateFeedbackInput
	if err := json.Unmarshal([]byte(allowed), &decoded); err != nil || decoded.AuthorName != "🌍" {
		t.Fatalf("strict accepted input = %+v, %v", decoded, err)
	}
	for _, field := range []string{
		`"submission_channel":"management_mcp"`, `"identity_status":"verified"`, `"verification_status":"verified_source"`,
		`"author_name":"repeat"`, `"AUTHOR_KIND":"human"`, `"author_kind":null`, `"author_kind":7`,
		`"author_kind":"\ud800"`, `"author_kind":"\udc01"`, `"author_kind":"\ud800\u0000"`, `"author_kind":"` + string([]byte{0xff}) + `"`,
	} {
		payload := strings.TrimSuffix(allowed, "}") + "," + field + "}"
		if err := json.Unmarshal([]byte(payload), &decoded); !errors.Is(err, ErrInvalidFeedback) {
			t.Fatalf("accepted forged or malformed input %q: %v", payload, err)
		}
	}
	for _, item := range []struct {
		payload string
		target  any
	}{
		{`{"anchor":{"type":"live_hint","live_hint":{"quote":"x","live_page_verified":true}}}`, &CreateFeedbackInput{}},
		{`{"anchor":{"type":"markdown_rendered","markdown_rendered":{"contributions":[]}}}`, &CreateFeedbackInput{}},
		{`{"submission_channel":"web"}`, &ReplyFeedbackInput{}},
		{`{"identity_status":"verified"}`, &ModerateFeedbackInput{}},
	} {
		if err := json.Unmarshal([]byte(item.payload), item.target); !errors.Is(err, ErrInvalidFeedback) {
			t.Fatalf("accepted spoofed input %s: %v", item.payload, err)
		}
	}
	for _, item := range []struct {
		name       string
		anchorType string
		selection  string
		coordinate string
		otherField string
	}{
		{"markdown source", "markdown_source", "markdown_source", "start_byte", ""},
		{"markdown rendered", "markdown_rendered", "markdown_rendered", "start_utf16", ""},
		{"stored projection", "stored_projection", "stored_projection", "start", `"file_path":""`},
	} {
		t.Run(item.name+" required zero coordinate", func(t *testing.T) {
			without := `{"anchor":{"type":"` + item.anchorType + `","` + item.selection + `":{` + item.otherField + `}}}`
			var missing CreateFeedbackInput
			if err := json.Unmarshal([]byte(without), &missing); !errors.Is(err, ErrInvalidFeedback) {
				t.Fatalf("missing required %s accepted: %v", item.coordinate, err)
			}
			withZeroFields := item.otherField
			if withZeroFields != "" {
				withZeroFields += ","
			}
			withZero := `{"anchor":{"type":"` + item.anchorType + `","` + item.selection + `":{` + withZeroFields + `"` + item.coordinate + `":0}}}`
			var explicitZero CreateFeedbackInput
			if err := json.Unmarshal([]byte(withZero), &explicitZero); err != nil {
				t.Fatalf("explicit zero %s rejected: %v", item.coordinate, err)
			}
		})
	}
	t.Run("stored projection requires explicit file path", func(t *testing.T) {
		withoutPath := `{"anchor":{"type":"stored_projection","stored_projection":{"start":0}}}`
		var missing CreateFeedbackInput
		if err := json.Unmarshal([]byte(withoutPath), &missing); !errors.Is(err, ErrInvalidFeedback) {
			t.Fatalf("missing stored_projection.file_path accepted: %v", err)
		}
		withEmptyPath := `{"anchor":{"type":"stored_projection","stored_projection":{"file_path":"","start":0}}}`
		var standalone CreateFeedbackInput
		if err := json.Unmarshal([]byte(withEmptyPath), &standalone); err != nil {
			t.Fatalf("explicit empty standalone file_path rejected: %v", err)
		}
	})
	requireFeedbackView(t, r, revision, 1)
}

func TestFeedbackMarkdownAnchorValidation(t *testing.T) {
	r := openTestV2(t, t.TempDir())
	revision := feedbackMarkdown(t, r, "markdown")
	origin := mdview.Origin{RevisionRef: mdview.RevisionRef{ArtifactID: revision.ArtifactID, RevisionID: revision.RevisionID}, SourceSHA256: revision.SourceSHA256}
	selection := mdview.SourceSelection{Version: mdview.SourceVersion, Origin: origin, ByteRange: mdview.ByteRange{StartByte: 4, EndByte: 6}, Quote: "π"}
	for i, item := range []struct {
		change func(*mdview.SourceSelection)
		err    error
	}{
		{func(s *mdview.SourceSelection) { s.Origin.SourceSHA256 = strings.Repeat("a", 64) }, mdview.ErrOriginMismatch},
		{func(s *mdview.SourceSelection) { s.Quote = "a" }, mdview.ErrQuoteMismatch},
		{func(s *mdview.SourceSelection) { s.StartByte = 5 }, mdview.ErrInvalidRange},
		{func(s *mdview.SourceSelection) { s.EndByte = 5 }, mdview.ErrInvalidRange},
		{func(s *mdview.SourceSelection) { s.EndByte = 500 }, mdview.ErrInvalidRange},
	} {
		candidate := selection
		item.change(&candidate)
		input := feedbackCreate(revision, i+1)
		input.Anchor = FeedbackAnchor{Type: FeedbackMarkdownSource, MarkdownSource: &candidate}
		if _, err := r.RESTFeedback().Create(revision.Project, revision.Artifact, input); !errors.Is(err, item.err) {
			t.Fatalf("invalid source %d = %v", i, err)
		}
	}
	requireFeedbackView(t, r, revision, 0)
	rendered := feedbackCreate(revision, 1)
	rendered.Anchor = FeedbackAnchor{Type: FeedbackMarkdownRendered, MarkdownRendered: &mdview.RenderedSelection{
		Version: mdview.RenderedVersion, Origin: origin, Block: 1, StartUTF16: 0, EndUTF16: 5, Quote: "a π z",
	}}
	got, err := r.WebFeedback().Create(revision.Project, revision.Artifact, rendered)
	if err != nil || got.Context.VerificationStatus != FeedbackVerifiedProjection || got.Context.LivePageVerified ||
		!reflect.DeepEqual(got.Context.Contributions, []mdview.ByteRange{{StartByte: 0, EndByte: 2}, {StartByte: 4, EndByte: 6}, {StartByte: 8, EndByte: 10}}) {
		t.Fatalf("rendered anchor result = %+v, %v", got.Context, err)
	}
}

func TestFeedbackHTMLHintsAndStoredProjection(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	standalone := publishTestRevision(t, r, NewArtifact{Project: "alpha", Artifact: "html", Format: FormatHTML, Source: []byte("<p>unique</p>")}, false)
	r1 := publishTestRevision(t, r, zipPublication(t, "site", "unique repeat repeat"), false)
	r2 := publishTestRevision(t, r, zipPublication(t, "site", "replacement"), true)
	for i, revision := range []Revision{standalone, r1, r1, r1} {
		quote := []string{"unique", "unique", "repeat", "no match"}[i]
		input := feedbackCreate(revision, i+1)
		input.Anchor = FeedbackAnchor{Type: FeedbackLiveHint, LiveHint: &FeedbackLiveObservation{Quote: quote, Path: "index.html", DOMHint: "p:nth-child(2)"}}
		result, err := r.WebFeedback().Create(revision.Project, revision.Artifact, input)
		if err != nil || result.Context.LivePageVerified || result.Context.VerificationStatus != FeedbackUnverified ||
			!reflect.DeepEqual(result.Context.Anchor, input.Anchor) || result.RevisionID != revision.RevisionID {
			t.Fatalf("live hint %q = %+v, %v", quote, result, err)
		}
		if i == 1 {
			change := *input.Anchor.LiveHint
			change.DOMHint = "#elsewhere"
			input.Anchor.LiveHint = &change
			if _, err := r.WebFeedback().Create(revision.Project, revision.Artifact, input); !errors.Is(err, ErrFeedbackConflict) {
				t.Fatalf("changed live hint replay = %v", err)
			}
		}
	}
	ref := HTMLRevision{Project: r1.Project, Artifact: r1.Artifact, ArtifactID: r1.ArtifactID, RevisionID: r1.RevisionID}
	projection, err := r.LoadHTMLProjection(t.Context(), ref, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	projected := feedbackCreate(r1, 10)
	projected.Anchor = FeedbackAnchor{Type: FeedbackStoredProjection, StoredProjection: &FeedbackStoredSelection{
		FilePath: projection.Path, FileSHA256: projection.SHA256,
		MappingVersion: projection.Version, Units: projection.Units,
		Start: 0, End: 6, Quote: "unique",
	}}
	stored, err := r.WebFeedback().Create(r1.Project, r1.Artifact, projected)
	if err != nil || stored.Context.VerificationStatus != FeedbackVerifiedProjection || len(stored.Context.Contributions) == 0 {
		t.Fatalf("verified stored projection = %+v, %v", stored, err)
	}
	invalid := feedbackCreate(r1, 11)
	invalid.Anchor = FeedbackAnchor{Type: FeedbackStoredProjection, StoredProjection: &FeedbackStoredSelection{
		FilePath: projection.Path, FileSHA256: strings.Repeat("d", 64),
		MappingVersion: htmlprojection.Version, Units: htmlprojection.Units,
		Start: 0, End: 6, Quote: "unique",
	}}
	if _, err := r.WebFeedback().Create(r1.Project, r1.Artifact, invalid); !errors.Is(err, ErrInvalidFeedback) {
		t.Fatalf("wrong stored projection digest = %v", err)
	}
	got, err := r.RESTFeedback().Create(r2.Project, r2.Artifact, feedbackCreate(r2, 12))
	if err != nil || got.Context.Anchor.Type != FeedbackRevisionOnly || got.Context.VerificationStatus != FeedbackUnverified {
		t.Fatalf("revision-only ZIP result = %+v, %v", got, err)
	}
	closeTestV2(t, r)
	r = openTestV2(t, dir)
	view := requireFeedbackView(t, r, r1, 5)
	historical, found := view.Event(1)
	if !found || historical.RevisionID != r1.RevisionID || historical.Context.Anchor.LiveHint.Quote != "unique" {
		t.Fatalf("historical ZIP event = %+v", historical)
	}
}

func TestFeedbackStoredProjectionReportsRetainedDigestMismatchAsUnavailable(t *testing.T) {
	r := openTestV2(t, t.TempDir())
	revision := publishTestRevision(t, r, NewArtifact{Project: "alpha", Artifact: "html", Format: FormatHTML, Source: []byte("<p>unique</p>")}, false)
	ref := HTMLRevision{Project: revision.Project, Artifact: revision.Artifact, ArtifactID: revision.ArtifactID, RevisionID: revision.RevisionID}
	projection, err := r.LoadHTMLProjection(t.Context(), ref, "")
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(r.payloadDir(revision.Project, revision.Artifact, revision.RevisionID), "source")
	source, err := os.ReadFile(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	source[3] = 'x'
	if err := os.WriteFile(sourcePath, source, 0o600); err != nil {
		t.Fatal(err)
	}
	input := feedbackCreate(revision, 1)
	input.Anchor = FeedbackAnchor{Type: FeedbackStoredProjection, StoredProjection: &FeedbackStoredSelection{
		FilePath: projection.Path, FileSHA256: projection.SHA256,
		MappingVersion: projection.Version, Units: projection.Units,
		Start: 0, End: 6, Quote: "unique",
	}}
	if _, err := r.WebFeedback().Create(revision.Project, revision.Artifact, input); !errors.Is(err, ErrHTMLUnavailable) || errors.Is(err, ErrInvalidFeedback) {
		t.Fatalf("retained digest mismatch error = %v", err)
	}
	closeTestV2(t, r)
}

func TestFeedbackStoredProjectionHonorsRetainedMetadataCaps(t *testing.T) {
	r, _ := newHTMLRepository(t)
	ref := createHTMLSite(t, r, map[string][]byte{"index.html": []byte("<p>retained selection</p>")})
	projection, err := r.LoadHTMLProjection(t.Context(), ref, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	input := CreateFeedbackInput{
		FeedbackWrite: FeedbackWrite{ArtifactID: ref.ArtifactID, RevisionID: ref.RevisionID, OperationID: fmt.Sprintf("%032x", 77)},
		Anchor: FeedbackAnchor{Type: FeedbackStoredProjection, StoredProjection: &FeedbackStoredSelection{
			FilePath: projection.Path, FileSHA256: projection.SHA256,
			MappingVersion: projection.Version, Units: projection.Units,
			Start: 0, End: 8, Quote: "retained",
		}},
		Body: "must respect projection metadata bound",
	}
	created, err := r.RESTFeedback().Create(ref.Project, ref.Artifact, input)
	if err != nil {
		t.Fatalf("initial stored projection = %v", err)
	}
	alternateSelection := input
	alternateSelection.FeedbackWrite.OperationID = fmt.Sprintf("%032x", 79)
	selection := *input.Anchor.StoredProjection
	selection.Start, selection.End, selection.Quote = 9, 18, "selection"
	alternateSelection.Anchor = FeedbackAnchor{Type: FeedbackStoredProjection, StoredProjection: &selection}
	if _, err := r.RESTFeedback().Create(ref.Project, ref.Artifact, alternateSelection); err != nil {
		t.Fatalf("alternate stored projection selection with a fresh operation = %v", err)
	}
	index := revisionIndex{ArtifactID: ref.ArtifactID}
	for next := 1; len(index.IDs) < 32_000; next++ {
		id := fmt.Sprintf("%032x", next)
		if id != ref.RevisionID {
			index.IDs = append(index.IDs, id)
		}
	}
	index.IDs = append(index.IDs, ref.RevisionID)
	indexPath := filepath.Join(r.projectsDir, ref.Project, ref.Artifact, revisionIndexesDir, ref.RevisionID+".json")
	indexBody, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	if len(indexBody) <= maxHTMLIndexBytes {
		t.Fatalf("retained index fixture is %d bytes; want more than %d", len(indexBody), maxHTMLIndexBytes)
	}
	if err := os.WriteFile(indexPath, indexBody, 0o640); err != nil {
		t.Fatal(err)
	}
	headPath := filepath.Join(r.projectsDir, ref.Project, ref.Artifact, revisionHeadName)
	head, err := r.readRevisionHead(ref.Project, ref.Artifact)
	if err != nil {
		t.Fatal(err)
	}
	head.IndexSHA256 = sha256Hex(indexBody)
	headBody, err := json.Marshal(head)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(headPath, headBody, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.GetRevision(ref.Project, ref.Artifact, ref.RevisionID); err != nil {
		t.Fatalf("ordinary pinned revision read rejected retained index: %v", err)
	}
	replayed, err := r.RESTFeedback().Create(ref.Project, ref.Artifact, input)
	if err != nil || replayed.Sequence != created.Sequence || replayed.ThreadID != created.ThreadID {
		t.Fatalf("identical stored projection retry above adapter metadata cap = %+v, %v", replayed, err)
	}
	conflictingReplay := input
	conflictingReplay.Anchor = alternateSelection.Anchor
	if _, err := r.RESTFeedback().Create(ref.Project, ref.Artifact, conflictingReplay); !errors.Is(err, ErrFeedbackConflict) {
		t.Fatalf("changed-selection stored projection retry above adapter metadata cap = %v, want operation conflict", err)
	}
	newOperation := input
	newOperation.OperationID = fmt.Sprintf("%032x", 78)
	if _, err := r.RESTFeedback().Create(ref.Project, ref.Artifact, newOperation); !errors.Is(err, ErrHTMLMetadataLimit) {
		t.Fatalf("new stored projection above adapter metadata cap = %v, want explicit metadata-limit error", err)
	}
}

func TestFeedbackConcurrentReplyStateAndModeration(t *testing.T) {
	dir := t.TempDir()
	r := openTestV2(t, dir)
	revision := feedbackMarkdown(t, r, "markdown")
	create := feedbackCreate(revision, 1)
	first, err := r.WebFeedback().Create(revision.Project, revision.Artifact, create)
	if err != nil {
		t.Fatal(err)
	}
	const replies = 24
	var wg sync.WaitGroup
	for i := 0; i < replies; i++ {
		wg.Go(func() {
			reply := ReplyFeedbackInput{FeedbackWrite: feedbackInput(revision, 10+i), ThreadID: first.ThreadID, Body: fmt.Sprintf("reply %d", i)}
			if _, err := r.RESTFeedback().Reply(revision.Project, revision.Artifact, reply); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Go(func() {
		_, err := r.ReplaceRevision(NewArtifact{Project: revision.Project, Artifact: revision.Artifact,
			Format: FormatMarkdown, Source: []byte("new publication")})
		if err != nil {
			t.Error(err)
		}
	})
	wg.Wait()
	before := requireFeedbackView(t, r, revision, 1+replies)
	bodies := make(map[string]bool)
	for sequence := uint64(2); sequence <= before.Version(); sequence++ {
		event, found := before.Event(sequence)
		detail, detailed := before.Comment(event.CommentID)
		if !found || !detailed || event.State != FeedbackStateOpen || event.ThreadVersion != sequence ||
			detail.Body == nil || bodies[*detail.Body] || event.RevisionID != revision.RevisionID {
			t.Fatalf("bad concurrent reply at %d: %+v", sequence, detail)
		}
		bodies[*detail.Body] = true
	}

	moderator := r.ManagementMCPFeedback()
	resolve := ModerateFeedbackInput{FeedbackWrite: feedbackInput(revision, 2), ThreadID: first.ThreadID,
		Action: FeedbackResolved, ExpectedVersion: 1}
	resolve.AuthorName = "Moderator"
	if _, err := moderator.Moderate(revision.Project, revision.Artifact, resolve); !errors.Is(err, ErrFeedbackVersion) {
		t.Fatalf("stale resolve = %v", err)
	}
	resolve.ExpectedVersion = before.Version()
	type resolution struct {
		input  ModerateFeedbackInput
		result FeedbackResult
		err    error
	}
	competing := resolve
	competing.OperationID = feedbackInput(revision, 5).OperationID
	outcomes := make(chan resolution, 2)
	for _, candidate := range []ModerateFeedbackInput{resolve, competing} {
		wg.Go(func() {
			result, err := moderator.Moderate(revision.Project, revision.Artifact, candidate)
			outcomes <- resolution{candidate, result, err}
		})
	}
	wg.Wait()
	accepted, stale := <-outcomes, <-outcomes
	if accepted.err != nil {
		accepted, stale = stale, accepted
	}
	resolve, resolved := accepted.input, accepted.result
	if accepted.err != nil || !errors.Is(stale.err, ErrFeedbackVersion) || resolved.State != FeedbackStateResolved || resolved.ThreadVersion != before.Version()+1 ||
		resolved.IdentityStatus != "declared" || resolved.SubmissionChannel != FeedbackManagementMCP {
		t.Fatalf("competing resolve results = %+v, %v and %v", resolved, accepted.err, stale.err)
	}
	competing.OperationID = feedbackInput(revision, 6).OperationID
	competing.ExpectedVersion = resolved.ThreadVersion
	if _, err := moderator.Moderate(revision.Project, revision.Artifact, competing); !errors.Is(err, ErrFeedbackState) {
		t.Fatalf("redundant resolve = %v", err)
	}
	lateReply := ReplyFeedbackInput{FeedbackWrite: feedbackInput(revision, 7), ThreadID: first.ThreadID, Body: "after resolve"}
	late, err := r.WebFeedback().Reply(revision.Project, revision.Artifact, lateReply)
	if err != nil || late.State != FeedbackStateResolved || late.ThreadVersion != resolved.ThreadVersion+1 {
		t.Fatalf("reply after resolve = %+v, %v", late, err)
	}
	reopen := resolve
	reopen.OperationID = feedbackInput(revision, 3).OperationID
	reopen.Action = FeedbackReopened
	reopen.ExpectedVersion = late.ThreadVersion
	reopened, err := r.ManagementRESTFeedback().Moderate(revision.Project, revision.Artifact, reopen)
	if err != nil || reopened.State != FeedbackStateOpen || reopened.SubmissionChannel != FeedbackREST {
		t.Fatalf("reopen result = %+v, %v", reopened, err)
	}
	replayed, err := moderator.Moderate(revision.Project, revision.Artifact, resolve)
	if err != nil || !reflect.DeepEqual(replayed, resolved) {
		t.Fatalf("resolve replay after reopen = %+v, %v", replayed, err)
	}
	if _, err := r.ManagementRESTFeedback().Moderate(revision.Project, revision.Artifact, resolve); !errors.Is(err, ErrFeedbackConflict) {
		t.Fatalf("moderation channel change = %v", err)
	}
	changedVersion := resolve
	changedVersion.ExpectedVersion++
	if _, err := moderator.Moderate(revision.Project, revision.Artifact, changedVersion); !errors.Is(err, ErrFeedbackConflict) {
		t.Fatalf("moderation version change = %v", err)
	}
	artifactDir := filepath.Join(r.projectsDir, revision.Project, revision.Artifact)
	authority := filepath.Join(artifactDir, feedbackName)
	snapshot, err := readFeedbackSnapshot(artifactDir, revision.ArtifactID, []string{revision.RevisionID})
	if err != nil {
		t.Fatal(err)
	}
	deletedDigest := snapshot.Operations[create.OperationID].Digest
	remove := ModerateFeedbackInput{FeedbackWrite: feedbackInput(revision, 4), ThreadID: first.ThreadID,
		CommentID: first.CommentID, Action: FeedbackCommentDeleted, ExpectedVersion: reopened.ThreadVersion}
	r.failpoint = failRevisionOperation(failFeedbackSync, syscall.ENOSPC)
	_, err = moderator.Moderate(revision.Project, revision.Artifact, remove)
	requireUncertainFeedback(t, err, remove.OperationID)
	_, err = r.WebFeedback().Create(revision.Project, revision.Artifact, create)
	requireUncertainFeedback(t, err, create.OperationID)
	r.failpoint = nil
	if _, err := r.WebFeedback().Create(revision.Project, revision.Artifact, create); !errors.Is(err, ErrFeedbackUnavailable) {
		t.Fatalf("retired retry = %v", err)
	}
	encodedBody, err := json.Marshal(create.Body)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(authority)
	if err != nil || bytes.Contains(raw, encodedBody) || bytes.Contains(raw, []byte(deletedDigest)) || deletedDigest == "" {
		t.Fatalf("authority retains deleted payload or digest: %v", err)
	}
	closeTestV2(t, r)
	r = openTestV2(t, dir)
	after := requireFeedbackView(t, r, revision, reopened.Sequence+1)
	tombstone, found := after.Event(first.Sequence)
	detail, detailed := after.Comment(first.CommentID)
	if !found || !detailed || !tombstone.Deleted || tombstone.AuthorID != first.AuthorID ||
		tombstone.State != first.State || tombstone.ThreadVersion != first.ThreadVersion ||
		tombstone.Action != first.Action || !reflect.DeepEqual(tombstone.Context, first.Context) || detail.Body != nil {
		t.Fatalf("historical tombstone = %+v", detail)
	}
	deletion, found := after.Event(after.Version())
	if !found || deletion.Action != FeedbackCommentDeleted || deletion.CommentID != first.CommentID ||
		deletion.ThreadVersion != reopened.ThreadVersion+1 || deletion.Sequence != after.Version() ||
		deletion.State != FeedbackStateOpen || deletion.SubmissionChannel != FeedbackManagementMCP {
		t.Fatalf("cursor continuation deletion = %+v", deletion)
	}
	tail, found := after.Event(before.Version())
	detail, detailed = after.Comment(tail.CommentID)
	if !found || !detailed || detail.Body == nil || !bodies[*detail.Body] {
		t.Fatalf("surviving reply = %+v", detail)
	}
	changed := create
	changed.Body = "attempted resurrection"
	if _, err := r.RESTFeedback().Create(revision.Project, revision.Artifact, changed); !errors.Is(err, ErrFeedbackUnavailable) {
		t.Fatalf("retired operation with changed fields = %v", err)
	}
	if got, err := r.ManagementMCPFeedback().Moderate(revision.Project, revision.Artifact, remove); err != nil || !reflect.DeepEqual(got.FeedbackEvent, deletion) {
		t.Fatalf("moderation replay after restart = %+v, %v", got, err)
	}
}

func requireUncertainFeedback(t *testing.T, err error, operationID string) {
	t.Helper()
	var uncertain *UncertainFeedbackError
	if !errors.As(err, &uncertain) || uncertain.OperationID != operationID || !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("expected uncertain operation %s, got %v", operationID, err)
	}
}

func TestFeedbackCommitFailureAndRecovery(t *testing.T) {
	for _, point := range []string{failFeedbackStageWrite, failFeedbackRename, failFeedbackSync} {
		t.Run(point, func(t *testing.T) {
			dir := t.TempDir()
			r := openTestV2(t, dir)
			revision := feedbackMarkdown(t, r, "markdown")
			create := feedbackCreate(revision, 1)
			first, err := r.WebFeedback().Create(revision.Project, revision.Artifact, create)
			if err != nil {
				t.Fatal(err)
			}
			reply := ReplyFeedbackInput{FeedbackWrite: feedbackInput(revision, 2), ThreadID: first.ThreadID, Body: "next"}
			r.failpoint = failRevisionOperation(point, syscall.ENOSPC)
			_, err = r.RESTFeedback().Reply(revision.Project, revision.Artifact, reply)
			if point == failFeedbackStageWrite {
				var uncertain *UncertainFeedbackError
				if !errors.Is(err, syscall.ENOSPC) || errors.As(err, &uncertain) {
					t.Fatalf("stage failure = %v", err)
				}
			} else {
				requireUncertainFeedback(t, err, reply.OperationID)
			}
			version := uint64(1)
			if point == failFeedbackSync {
				version++
			}
			observed := requireFeedbackView(t, r, revision, version)
			artifactDir := filepath.Join(r.projectsDir, revision.Project, revision.Artifact)
			stages, err := filepath.Glob(filepath.Join(artifactDir, feedbackStagePrefix+"*"))
			if err != nil || (len(stages) == 1) != (point == failFeedbackRename) {
				t.Fatalf("unexpected stage state: %v, %v", stages, err)
			}
			closeTestV2(t, r)

			if point == failFeedbackRename {
				faulted, err := openV2(dir, failRevisionOperation(failRecoveryAuthoritySync, syscall.EIO))
				if faulted != nil {
					closeTestV2(t, faulted)
				}
				if !errors.Is(err, syscall.EIO) {
					t.Fatalf("recovery sync failure = %v", err)
				}
				if _, err := os.Stat(stages[0]); err != nil {
					t.Fatalf("stage removed before sync: %v", err)
				}
			}

			r = openTestV2(t, dir)
			requireFeedbackView(t, r, revision, version)
			for _, stage := range stages {
				assertRevisionPathAbsent(t, stage)
			}
			got, err := r.RESTFeedback().Reply(revision.Project, revision.Artifact, reply)
			if err != nil || got.Sequence != 2 || got.Body == nil || *got.Body != reply.Body {
				t.Fatalf("reconciled retry = %+v, %v", got, err)
			}
			if previous, found := observed.Event(2); point == failFeedbackSync && (!found || previous.CommentID != got.CommentID || previous.AuthorID != got.AuthorID) {
				t.Fatalf("restarted retry changed committed result: %+v, %+v", previous, got)
			}
			requireFeedbackView(t, r, revision, 2)
		})
	}
}

func TestFeedbackRecoveryValidatesCatalogBeforeCleanup(t *testing.T) {
	for _, corrupt := range []string{"headless", "schema", "membership", "sequence", "operation", "inconsistent state", "nonregular"} {
		t.Run(corrupt, func(t *testing.T) {
			dir := t.TempDir()
			r := openTestV2(t, dir)
			earlier := feedbackMarkdown(t, r, "earlier")
			later := feedbackMarkdown(t, r, "later")
			if _, err := r.RESTFeedback().Create(later.Project, later.Artifact, feedbackCreate(later, 1)); err != nil {
				t.Fatal(err)
			}
			earlyDir := filepath.Join(r.projectsDir, earlier.Project, earlier.Artifact)
			laterDir := filepath.Join(r.projectsDir, later.Project, later.Artifact)
			stage := filepath.Join(earlyDir, feedbackStagePrefix+strings.Repeat("a", 32))
			manual := filepath.Join(earlyDir, feedbackStagePrefix+"operator")
			opaque := filepath.Join(earlyDir, "review.json")
			for _, path := range []string{stage, manual, opaque} {
				writeRevisionFixture(t, path, []byte("keep evidence"))
			}
			snapshot, err := readFeedbackSnapshot(laterDir, later.ArtifactID, []string{later.RevisionID})
			if err != nil {
				t.Fatal(err)
			}
			closeTestV2(t, r)
			authority := filepath.Join(laterDir, feedbackName)
			original, err := os.ReadFile(authority)
			if err != nil {
				t.Fatal(err)
			}
			headPath := filepath.Join(laterDir, revisionHeadName)
			head, err := os.ReadFile(headPath)
			if err != nil {
				t.Fatal(err)
			}
			switch corrupt {
			case "headless":
				removeFixture(t, headPath)
			case "nonregular":
				removeFixture(t, authority)
				if err := os.Symlink(opaque, authority); err != nil {
					t.Fatal(err)
				}
			default:
				switch corrupt {
				case "schema":
					snapshot.Schema++
				case "membership":
					for id, thread := range snapshot.Threads {
						thread.RevisionID = strings.Repeat("f", 32)
						snapshot.Threads[id] = thread
					}
				case "sequence":
					snapshot.Events[0].Sequence++
				case "operation":
					snapshot.Operations[feedbackInput(later, 1).OperationID] = feedbackOperation{Sequence: 1}
				case "inconsistent state":
					snapshot.Events[0].State = FeedbackStateResolved
				}
				broken, err := json.Marshal(snapshot)
				if err != nil {
					t.Fatal(err)
				}
				writeRevisionFixture(t, authority, broken)
			}
			if faulted, err := OpenV2(dir); !errors.Is(err, ErrCorrupt) {
				if faulted != nil {
					closeTestV2(t, faulted)
				}
				t.Fatalf("corrupt recovery = %v", err)
			}
			for _, path := range []string{stage, manual, opaque, authority} {
				if _, err := os.Lstat(path); err != nil {
					t.Errorf("missing evidence at %s: %v", path, err)
				}
			}
			if corrupt == "nonregular" {
				removeFixture(t, authority)
			}
			writeRevisionFixture(t, headPath, head)
			writeRevisionFixture(t, authority, original)
			r = openTestV2(t, dir)
			requireFeedbackView(t, r, later, 1)
			assertRevisionPathAbsent(t, stage)
			for _, path := range []string{manual, opaque} {
				if got, err := os.ReadFile(path); err != nil || string(got) != "keep evidence" {
					t.Fatalf("opaque file %s = %q, %v", path, got, err)
				}
			}
		})
	}
}

func TestFeedbackNamespaceDeletionAndSlugReuse(t *testing.T) {
	for _, scope := range []string{"artifact", "project"} {
		t.Run(scope, func(t *testing.T) {
			dir := t.TempDir()
			r := openTestV2(t, dir)
			old := feedbackMarkdown(t, r, "markdown")
			input := feedbackCreate(old, 1)
			first, err := r.WebFeedback().Create(old.Project, old.Artifact, input)
			if err != nil {
				t.Fatal(err)
			}
			replyDone := make(chan error, 1)
			go func() {
				reply := ReplyFeedbackInput{FeedbackWrite: feedbackInput(old, 2), ThreadID: first.ThreadID, Body: "concurrent reply"}
				_, err := r.RESTFeedback().Reply(old.Project, old.Artifact, reply)
				replyDone <- err
			}()
			var deleteErr error
			if scope == "project" {
				deleteErr = r.DeleteProject(old.Project, old.Project)
			} else {
				deleteErr = r.DeleteArtifact(old.Project, old.Artifact)
			}
			if err := <-replyDone; err != nil && !errors.Is(err, ErrNotFound) {
				t.Fatalf("concurrent reply during namespace deletion = %v", err)
			}
			if deleteErr != nil {
				t.Fatal(deleteErr)
			}
			assertRevisionPathAbsent(t, filepath.Join(r.projectsDir, old.Project, old.Artifact, feedbackName))
			closeTestV2(t, r)
			r = openTestV2(t, dir)
			newRevision := feedbackMarkdown(t, r, old.Artifact)
			if _, err := r.ReadFeedback(feedbackRef(old)); !errors.Is(err, ErrFeedbackUnavailable) {
				t.Fatalf("old view after recreation = %v", err)
			}
			if _, err := r.WebFeedback().Create(old.Project, old.Artifact, input); !errors.Is(err, ErrFeedbackUnavailable) {
				t.Fatalf("old retry after recreation = %v", err)
			}
			requireFeedbackView(t, r, newRevision, 0)
			input.FeedbackWrite = feedbackInput(newRevision, 1)
			result, err := r.WebFeedback().Create(newRevision.Project, newRevision.Artifact, input)
			if err != nil || result.CommentID == first.CommentID || result.ArtifactID == old.ArtifactID {
				t.Fatalf("new artifact write = %+v, %v", result, err)
			}
		})
	}
}
