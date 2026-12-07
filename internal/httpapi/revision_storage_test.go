//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package httpapi

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"aidrop/internal/config"
	"aidrop/internal/storage"
)

func TestRESTAdaptersWithV2Storage(t *testing.T) {
	repository, err := storage.OpenV2(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repository.Close(); err != nil {
			t.Error(err)
		}
	})
	const token = "test-token"
	const path = "/api/v1/projects/demo/artifacts/site"
	handler := NewHandler(config.Config{BearerToken: token}, repository)
	request := func(method, path, format string, body []byte) *http.Request {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", format)
		return req
	}

	archive := makeTestZIP(t, map[string][]byte{
		"wrapped/index.html":    []byte("<h1>Original</h1>"),
		"wrapped/assets/app.js": []byte("/* asset */"),
	})
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, request(http.MethodPost, path, string(storage.FormatZIP), archive))
	if created.Code != http.StatusCreated {
		t.Fatalf("ZIP POST = %d, %s", created.Code, created.Body)
	}
	ids, err := repository.ListRevisionIDs("demo", "site")
	if err != nil || len(ids) != 1 {
		t.Fatalf("first publication IDs = %v, %v", ids, err)
	}

	blocked := &blockedSourceResponse{
		ResponseRecorder: httptest.NewRecorder(),
		writing:          make(chan struct{}),
		release:          make(chan struct{}),
	}
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(blocked, request(http.MethodGet, path+"/source", "", nil))
		close(done)
	}()
	defer func() {
		close(blocked.release)
		<-done
		if blocked.Code != http.StatusOK || !bytes.Equal(blocked.Body.Bytes(), archive) {
			t.Errorf("in-flight GET returned %d and %d bytes, want the original ZIP", blocked.Code, blocked.Body.Len())
		}
	}()
	select {
	case <-blocked.writing:
	case <-time.After(5 * time.Second):
		t.Fatal("source request never reached response writing")
	}

	updated := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request(http.MethodPut, path, string(storage.FormatMarkdown), []byte("# Updated\n")))
		updated <- response
	}()
	select {
	case response := <-updated:
		if response.Code != http.StatusOK {
			t.Fatalf("concurrent PUT = %d, %s", response.Code, response.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("PUT blocked behind the source response")
	}
	currentIDs, err := repository.ListRevisionIDs("demo", "site")
	if err != nil || len(currentIDs) != 2 || !slices.Equal(currentIDs[:1], ids) {
		t.Fatalf("committed publication IDs = %v, %v", currentIDs, err)
	}
	file, err := repository.GetRevisionSiteFile("demo", "site", ids[0], "assets/app.js")
	if err != nil || string(file) != "/* asset */" {
		t.Fatalf("pinned ZIP file after Markdown PUT = %q, %v", file, err)
	}
}

type blockedSourceResponse struct {
	*httptest.ResponseRecorder
	writing chan struct{}
	release chan struct{}
}

func (response *blockedSourceResponse) Write(body []byte) (int, error) {
	close(response.writing)
	<-response.release
	return response.ResponseRecorder.Write(body)
}
