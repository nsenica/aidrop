package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxFeedbackBodyBytes = 4 << 10

func validFeedbackBody(body string) bool {
	return len(body) <= maxFeedbackBodyBytes && utf8.ValidString(body) &&
		strings.TrimSpace(body) != "" && !strings.ContainsRune(body, 0)
}

func (a FeedbackAuthorInput) normalized() (FeedbackAuthorInput, error) {
	if len(a.AuthorName) > 512 || !utf8.ValidString(a.AuthorName) || utf8.RuneCountInString(a.AuthorName) > 128 {
		return FeedbackAuthorInput{}, fmt.Errorf("%w: author_name must be at most 128 Unicode scalars and 512 UTF-8 bytes", ErrInvalidFeedback)
	}
	if strings.TrimSpace(a.AuthorName) == "" {
		a.AuthorName = ""
	} else if strings.ContainsFunc(a.AuthorName, unicode.IsControl) {
		return FeedbackAuthorInput{}, fmt.Errorf("%w: author_name contains a control character", ErrInvalidFeedback)
	}
	if len(a.AuthorID) > 128 {
		return FeedbackAuthorInput{}, fmt.Errorf("%w: author_id must be at most 128 ASCII characters", ErrInvalidFeedback)
	}
	if strings.Trim(a.AuthorID, " \t\r\n") == "" {
		a.AuthorID = ""
	} else {
		for _, c := range a.AuthorID {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._:-", c)) {
				return FeedbackAuthorInput{}, fmt.Errorf("%w: author_id permits ASCII letters, digits and ._:-", ErrInvalidFeedback)
			}
		}
	}
	if strings.Trim(a.AuthorKind, " \t\r\n") == "" {
		a.AuthorKind = ""
	}
	switch a.AuthorKind {
	case "", "human", "agent", "unknown":
	default:
		return FeedbackAuthorInput{}, fmt.Errorf("%w: author_kind must be human, agent or unknown", ErrInvalidFeedback)
	}
	return a, nil
}

func (a FeedbackAuthorInput) attribution(channel FeedbackChannel) (FeedbackAttribution, error) {
	if a.AuthorID == "" {
		id, err := newPayloadID()
		if err != nil {
			return FeedbackAttribution{}, err
		}
		a.AuthorID = id
	}
	if a.AuthorName == "" {
		a.AuthorName = "Anonymous"
	}
	if a.AuthorKind == "" {
		a.AuthorKind = "unknown"
	}
	return FeedbackAttribution{a, "declared", channel}, nil
}

func (a FeedbackAttribution) valid() bool {
	author, err := a.FeedbackAuthorInput.normalized()
	return err == nil && author == a.FeedbackAuthorInput &&
		author.AuthorID != "" && author.AuthorName != "" && author.AuthorKind != "" &&
		a.IdentityStatus == "declared" &&
		(a.SubmissionChannel == FeedbackWeb || a.SubmissionChannel == FeedbackREST || a.SubmissionChannel == FeedbackManagementMCP)
}

func (input *CreateFeedbackInput) UnmarshalJSON(body []byte) error {
	type wire CreateFeedbackInput
	var decoded wire
	if err := decodeFeedbackInput(body, &decoded); err != nil {
		return err
	}
	if err := requireFeedbackAnchorFields(body, decoded.Anchor.Type); err != nil {
		return err
	}
	*input = CreateFeedbackInput(decoded)
	return nil
}

func requireFeedbackAnchorFields(body []byte, anchorType FeedbackAnchorType) error {
	var request struct {
		Anchor json.RawMessage `json:"anchor"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return fmt.Errorf("%w: malformed anchor", ErrInvalidFeedback)
	}
	required := []string(nil)
	switch anchorType {
	case FeedbackMarkdownSource:
		required = []string{"start_byte"}
	case FeedbackMarkdownRendered:
		required = []string{"start_utf16"}
	case FeedbackStoredProjection:
		required = []string{"file_path", "start"}
	default:
		return nil
	}
	var anchor struct {
		MarkdownSource   map[string]json.RawMessage `json:"markdown_source"`
		MarkdownRendered map[string]json.RawMessage `json:"markdown_rendered"`
		StoredProjection map[string]json.RawMessage `json:"stored_projection"`
	}
	if err := json.Unmarshal(request.Anchor, &anchor); err != nil {
		return fmt.Errorf("%w: malformed anchor", ErrInvalidFeedback)
	}
	var fields map[string]json.RawMessage
	switch anchorType {
	case FeedbackMarkdownSource:
		fields = anchor.MarkdownSource
	case FeedbackMarkdownRendered:
		fields = anchor.MarkdownRendered
	case FeedbackStoredProjection:
		fields = anchor.StoredProjection
	}
	for _, name := range required {
		if _, ok := fields[name]; !ok {
			return fmt.Errorf("%w: anchor requires %s", ErrInvalidFeedback, name)
		}
	}
	return nil
}

func (input *ReplyFeedbackInput) UnmarshalJSON(body []byte) error {
	type wire ReplyFeedbackInput
	var decoded wire
	if err := decodeFeedbackInput(body, &decoded); err != nil {
		return err
	}
	*input = ReplyFeedbackInput(decoded)
	return nil
}

func (input *PublicReplyFeedbackInput) UnmarshalJSON(body []byte) error {
	type wire PublicReplyFeedbackInput
	var decoded wire
	if err := decodeFeedbackInput(body, &decoded); err != nil {
		return err
	}
	*input = PublicReplyFeedbackInput(decoded)
	return nil
}

func (input *PublicThreadModerationInput) UnmarshalJSON(body []byte) error {
	type wire PublicThreadModerationInput
	var decoded wire
	if err := decodeFeedbackInput(body, &decoded); err != nil {
		return err
	}
	*input = PublicThreadModerationInput(decoded)
	return nil
}

func (input *PublicCommentDeletionInput) UnmarshalJSON(body []byte) error {
	type wire PublicCommentDeletionInput
	var decoded wire
	if err := decodeFeedbackInput(body, &decoded); err != nil {
		return err
	}
	*input = PublicCommentDeletionInput(decoded)
	return nil
}

func (input *ModerateFeedbackInput) UnmarshalJSON(body []byte) error {
	type wire ModerateFeedbackInput
	var decoded wire
	if err := decodeFeedbackInput(body, &decoded); err != nil {
		return err
	}
	*input = ModerateFeedbackInput(decoded)
	return nil
}

func decodeFeedbackInput(body []byte, input any) error {
	if err := ValidateFeedbackJSONUnicode(body); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(input); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidFeedback, err)
	}

	// encoding/json accepts case-insensitive field names, duplicate keys and
	// null in string fields. Require exact, unambiguous fields for retry intent.
	decoder = json.NewDecoder(bytes.NewReader(body))
	if err := checkFeedbackFields(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("%w: expected one JSON object", ErrInvalidFeedback)
	}
	return nil
}

func checkFeedbackFields(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidFeedback, err)
	}
	if token == nil {
		return fmt.Errorf("%w: null is not a feedback field value", ErrInvalidFeedback)
	}
	if token != json.Delim('{') {
		return nil
	}
	seen := make(map[string]bool)
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidFeedback, err)
		}
		name := key.(string)
		if seen[name] || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz_0123456789") != "" {
			return fmt.Errorf("%w: duplicate or noncanonical field %q", ErrInvalidFeedback, name)
		}
		seen[name] = true
		if err := checkFeedbackFields(decoder); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}

// ValidateFeedbackJSONUnicode rejects lossy decoding of feedback JSON.
func ValidateFeedbackJSONUnicode(body []byte) error {
	if !utf8.Valid(body) || !validFeedbackUnicodeEscapes(body) {
		return fmt.Errorf("%w: malformed JSON Unicode", ErrInvalidFeedback)
	}
	return nil
}

// encoding/json otherwise replaces unpaired escaped UTF-16 surrogates with
// U+FFFD. Accept a literal or escaped U+FFFD, and reject malformed pairs.
func validFeedbackUnicodeEscapes(body []byte) bool {
	valid, _ := validFeedbackUnicodeEscapesWithContext(context.Background(), body)
	return valid
}

func validFeedbackUnicodeEscapesWithContext(ctx context.Context, body []byte) (bool, error) {
	for i := 0; i+1 < len(body); i++ {
		if i&4095 == 0 {
			if err := ctx.Err(); err != nil {
				return false, err
			}
		}
		if body[i] != '\\' {
			continue
		}
		i++
		if body[i] != 'u' || i+4 >= len(body) {
			continue
		}
		first := strings.ToLower(string(body[i+1 : i+3]))
		i += 4
		switch first {
		case "d8", "d9", "da", "db":
			if i+6 >= len(body) || body[i+1] != '\\' || body[i+2] != 'u' {
				return false, nil
			}
			second := strings.ToLower(string(body[i+3 : i+5]))
			if second != "dc" && second != "dd" && second != "de" && second != "df" {
				return false, nil
			}
			i += 6
		case "dc", "dd", "de", "df":
			return false, nil
		}
	}
	return true, nil
}
