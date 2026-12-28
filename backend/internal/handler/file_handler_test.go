// Copyright The Linux Foundation and each contributor to LFX.
// SPDX-License-Identifier: MIT

package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/domain/models"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/handler"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/infrastructure/auth"
	"github.com/linuxfoundation/lfx-v2-mentorship-service/internal/service"
)

type stubFileSvc struct {
	authorizeLogo       func(context.Context, string) error
	uploadProgramLogo   func(context.Context, string, []byte) (*models.UploadedFile, error)
	downloadProgramLogo func(context.Context, *models.Program, string) (*domain.StoredObject, error)
	authorizeTask       func(context.Context, string, string) error
	uploadTaskFile      func(context.Context, string, string, string, []byte) (*models.UploadedFile, error)
	downloadTaskFile    func(context.Context, string, string, string) (*domain.StoredObject, string, error)
	deleteErr           error
}

func (s *stubFileSvc) AuthorizeProgramLogoUpload(ctx context.Context, id string) error {
	if s.authorizeLogo == nil {
		return nil
	}
	return s.authorizeLogo(ctx, id)
}

func (s *stubFileSvc) UploadProgramLogo(ctx context.Context, id string, data []byte) (*models.UploadedFile, error) {
	return s.uploadProgramLogo(ctx, id, data)
}

func (s *stubFileSvc) DownloadProgramLogo(ctx context.Context, p *models.Program, byteRange string) (*domain.StoredObject, error) {
	return s.downloadProgramLogo(ctx, p, byteRange)
}

func (s *stubFileSvc) DeleteProgramLogo(context.Context, string) error { return s.deleteErr }

func (s *stubFileSvc) DeleteTaskFile(context.Context, string, string) error { return s.deleteErr }

func (s *stubFileSvc) AuthorizeTaskFileUpload(ctx context.Context, id, actorID string) error {
	if s.authorizeTask == nil {
		return nil
	}
	return s.authorizeTask(ctx, id, actorID)
}

func (s *stubFileSvc) UploadTaskFile(ctx context.Context, id, actorID, filename string, data []byte) (*models.UploadedFile, error) {
	return s.uploadTaskFile(ctx, id, actorID, filename, data)
}

func (s *stubFileSvc) DownloadTaskFile(ctx context.Context, id, actorID, byteRange string) (*domain.StoredObject, string, error) {
	return s.downloadTaskFile(ctx, id, actorID, byteRange)
}

func withPrincipal(r *http.Request, userID string) *http.Request {
	return r.WithContext(auth.ContextWithPrincipal(r.Context(), &models.Principal{UserID: userID, Username: userID}))
}

func multipartBody(t *testing.T, field, filename string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.WriteField("caption", "ignored"); err != nil {
		t.Fatal(err)
	}
	part, err := w.CreateFormFile(field, filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, w.FormDataContentType()
}

func TestFileHandler_UploadProgramLogo(t *testing.T) {
	var gotID string
	var gotData []byte
	h := handler.NewFileHandler(&stubFileSvc{
		uploadProgramLogo: func(_ context.Context, id string, data []byte) (*models.UploadedFile, error) {
			gotID, gotData = id, data
			return &models.UploadedFile{PublicURL: "https://cdn/x", Filename: "logo.png", ContentType: "image/png", Size: int64(len(data))}, nil
		},
	}, &stubProgramSvc{})

	r := httptest.NewRequest(http.MethodPost, "/v1/programs/p1/logo-upload", strings.NewReader("png-bytes"))
	r = withPrincipal(requestWithChiParam(r, "id", "p1"), "u1")
	w := httptest.NewRecorder()
	h.UploadProgramLogo(w, r)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d; want 201: %s", w.Code, w.Body)
	}
	if gotID != "p1" || string(gotData) != "png-bytes" {
		t.Fatalf("service got id=%q data=%q", gotID, gotData)
	}
	var body models.UploadedFile
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil || body.PublicURL != "https://cdn/x" {
		t.Fatalf("body = %+v, err = %v", body, err)
	}
}

func TestFileHandler_UploadProgramLogo_DeniedBeforeBodyIsRead(t *testing.T) {
	var authorizedID string
	h := handler.NewFileHandler(&stubFileSvc{
		authorizeLogo: func(_ context.Context, id string) error {
			authorizedID = id
			return domain.ErrForbidden
		},
		uploadProgramLogo: func(context.Context, string, []byte) (*models.UploadedFile, error) {
			t.Fatal("a denied caller's upload must not reach the service")
			return nil, nil
		},
	}, &stubProgramSvc{})

	body := strings.NewReader("png-bytes")
	r := httptest.NewRequest(http.MethodPost, "/v1/programs/p1/logo-upload", body)
	r = withPrincipal(requestWithChiParam(r, "id", "p1"), "u1")
	w := httptest.NewRecorder()
	h.UploadProgramLogo(w, r)

	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d; want 403", w.Code)
	}
	if authorizedID != "p1" || body.Len() != len("png-bytes") {
		t.Fatalf("authorized %q, unread body = %d bytes; want p1 and the body untouched", authorizedID, body.Len())
	}
}

func TestFileHandler_UploadProgramLogo_TooLarge(t *testing.T) {
	h := handler.NewFileHandler(&stubFileSvc{
		uploadProgramLogo: func(context.Context, string, []byte) (*models.UploadedFile, error) {
			t.Fatal("service must not be called for an oversized body")
			return nil, nil
		},
	}, &stubProgramSvc{})

	r := httptest.NewRequest(http.MethodPost, "/v1/programs/p1/logo-upload", bytes.NewReader(make([]byte, service.MaxLogoBytes+1)))
	r = withPrincipal(requestWithChiParam(r, "id", "p1"), "u1")
	w := httptest.NewRecorder()
	h.UploadProgramLogo(w, r)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d; want 413", w.Code)
	}
}

func TestFileHandler_PrincipalRoutesRequirePrincipal(t *testing.T) {
	h := handler.NewFileHandler(&stubFileSvc{}, &stubProgramSvc{})
	routes := map[string]http.HandlerFunc{
		"program logo upload": h.UploadProgramLogo,
		"program logo delete": h.DeleteProgramLogo,
		"task file upload":    h.UploadTaskFile,
		"task file download":  h.DownloadTaskFile,
		"task file delete":    h.DeleteTaskFile,
	}
	for name, route := range routes {
		r := requestWithChiParam(httptest.NewRequest(http.MethodPost, "/v1/x", strings.NewReader("x")), "id", "x1")
		w := httptest.NewRecorder()
		route(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d; want 401", name, w.Code)
		}
	}
}

func TestFileHandler_DownloadProgramLogo_HiddenProgramIsNotFound(t *testing.T) {
	h := handler.NewFileHandler(&stubFileSvc{
		downloadProgramLogo: func(context.Context, *models.Program, string) (*domain.StoredObject, error) {
			t.Fatal("hidden program logo must not be read")
			return nil, nil
		},
	}, &stubProgramSvc{
		getByID: func(_ context.Context, id string) (*models.Program, error) {
			return &models.Program{ID: id, Status: models.ProgramStatusHidden}, nil
		},
	})
	r := requestWithChiParam(httptest.NewRequest(http.MethodGet, "/v1/programs/x/logo-download", nil), "id", "0b9a3f4e-6d5c-4b3a-9f8e-7d6c5b4a3f2e")
	w := httptest.NewRecorder()
	h.DownloadProgramLogo(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d; want 404", w.Code)
	}
}

func TestFileHandler_DownloadProgramLogo_StreamsPublicImage(t *testing.T) {
	h := handler.NewFileHandler(&stubFileSvc{
		downloadProgramLogo: func(context.Context, *models.Program, string) (*domain.StoredObject, error) {
			return &domain.StoredObject{
				Body:          io.NopCloser(strings.NewReader("PNG")),
				ContentType:   "image/png",
				CacheControl:  "public, max-age=86400",
				ContentLength: 3,
			}, nil
		},
	}, &stubProgramSvc{})
	r := requestWithChiParam(httptest.NewRequest(http.MethodGet, "/v1/programs/x/logo-download", nil), "id", "0b9a3f4e-6d5c-4b3a-9f8e-7d6c5b4a3f2e")
	w := httptest.NewRecorder()
	h.DownloadProgramLogo(w, r)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "public, max-age=86400" || w.Header().Get("Content-Disposition") != "" {
		t.Fatalf("status = %d, headers = %v", w.Code, w.Header())
	}
}

func TestFileHandler_DeleteRoutes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{nil, http.StatusNoContent},
		{domain.ErrStateLocked, http.StatusConflict},
		{domain.ErrForbidden, http.StatusForbidden},
	} {
		h := handler.NewFileHandler(&stubFileSvc{deleteErr: tc.err}, &stubProgramSvc{})
		for name, route := range map[string]http.HandlerFunc{
			"program logo": h.DeleteProgramLogo,
			"task file":    h.DeleteTaskFile,
		} {
			r := withPrincipal(requestWithChiParam(httptest.NewRequest(http.MethodDelete, "/v1/x", nil), "id", "x1"), "u1")
			w := httptest.NewRecorder()
			route(w, r)
			if w.Code != tc.want {
				t.Errorf("%s with %v: status = %d; want %d", name, tc.err, w.Code, tc.want)
			}
		}
	}
}

func TestFileHandler_UploadTaskFile(t *testing.T) {
	var gotActor, gotName string
	var gotData []byte
	h := handler.NewFileHandler(&stubFileSvc{
		uploadTaskFile: func(_ context.Context, _, actorID, filename string, data []byte) (*models.UploadedFile, error) {
			gotActor, gotName, gotData = actorID, filename, data
			return &models.UploadedFile{Filename: "essay.pdf", ContentType: "application/pdf", Size: int64(len(data))}, nil
		},
	}, &stubProgramSvc{})

	body, contentType := multipartBody(t, "file", "essay.pdf", []byte("%PDF-1.7"))
	r := httptest.NewRequest(http.MethodPost, "/v1/tasks/t1/file-upload", body)
	r.Header.Set("Content-Type", contentType)
	r = withPrincipal(requestWithChiParam(r, "id", "t1"), "mentee")
	w := httptest.NewRecorder()
	h.UploadTaskFile(w, r)

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d; want 201: %s", w.Code, w.Body)
	}
	if gotActor != "mentee" || gotName != "essay.pdf" || string(gotData) != "%PDF-1.7" {
		t.Fatalf("service got actor=%q name=%q data=%q", gotActor, gotName, gotData)
	}
}

func taskUploadRequest(t *testing.T, userID string, data []byte) (*http.Request, *bytes.Buffer) {
	t.Helper()
	body, contentType := multipartBody(t, "file", "essay.pdf", data)
	r := httptest.NewRequest(http.MethodPost, "/v1/tasks/t1/file-upload", body)
	r.Header.Set("Content-Type", contentType)
	return withPrincipal(requestWithChiParam(r, "id", "t1"), userID), body
}

func TestFileHandler_UploadTaskFile_DeniedBeforeBodyIsRead(t *testing.T) {
	h := handler.NewFileHandler(&stubFileSvc{
		authorizeTask: func(_ context.Context, id, actorID string) error {
			if id != "t1" || actorID != "mentee" {
				t.Errorf("authorized task %q for %q; want t1 for mentee", id, actorID)
			}
			return domain.ErrStateLocked
		},
	}, &stubProgramSvc{})

	r, body := taskUploadRequest(t, "mentee", []byte("%PDF-1.7"))
	size := body.Len()
	w := httptest.NewRecorder()
	h.UploadTaskFile(w, r)

	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d; want 409", w.Code)
	}
	if body.Len() != size {
		t.Fatalf("%d of %d body bytes left; want the body untouched", body.Len(), size)
	}
}

// Uploads are buffered whole, so what they hold at once must not grow with the number of clients.
func TestFileHandler_UploadsAreBoundedInMemory(t *testing.T) {
	const largest = service.MaxTaskFileBytes
	storing := make(chan struct{})
	finish := make(chan struct{})
	h := handler.NewFileHandler(&stubFileSvc{
		uploadTaskFile: func(context.Context, string, string, string, []byte) (*models.UploadedFile, error) {
			storing <- struct{}{}
			<-finish
			return &models.UploadedFile{}, nil
		},
		uploadProgramLogo: func(context.Context, string, []byte) (*models.UploadedFile, error) {
			return &models.UploadedFile{}, nil
		},
	}, &stubProgramSvc{})
	upload := func(userID string, size int) (int, bool) {
		r, body := taskUploadRequest(t, userID, make([]byte, size))
		before := body.Len()
		w := httptest.NewRecorder()
		h.UploadTaskFile(w, r)
		return w.Code, body.Len() == before
	}
	uploadLogo := func(userID string) int {
		r := httptest.NewRequest(http.MethodPost, "/v1/programs/p1/logo-upload", bytes.NewReader(make([]byte, service.MaxLogoBytes)))
		w := httptest.NewRecorder()
		h.UploadProgramLogo(w, withPrincipal(requestWithChiParam(r, "id", "p1"), userID))
		return w.Code
	}
	refused := func(name, userID string) {
		t.Helper()
		if code, untouched := upload(userID, largest); code != http.StatusTooManyRequests || !untouched {
			t.Errorf("%s: status = %d, body untouched = %v; want 429 with the body unread", name, code, untouched)
		}
	}

	codes := make(chan int, 3)
	start := func(userID string) {
		t.Helper()
		go func() {
			code, _ := upload(userID, largest)
			codes <- code
		}()
		select {
		case <-storing:
		case code := <-codes:
			t.Fatalf("upload by %s was not admitted: status = %d", userID, code)
		}
	}
	start("u1")
	refused("second largest upload by one user", "u1")
	start("u2")
	start("u3")
	refused("upload past the pod's budget", "u4")
	if code := uploadLogo("u4"); code != http.StatusCreated {
		t.Errorf("logo that fits what is left: status = %d; want 201", code)
	}
	if code := uploadLogo("u1"); code != http.StatusTooManyRequests {
		t.Errorf("logo by a user at their cap: status = %d; want 429", code)
	}

	close(finish)
	for range 3 {
		if code := <-codes; code != http.StatusCreated {
			t.Errorf("admitted upload: status = %d; want 201", code)
		}
	}
	go func() { <-storing }()
	if code, _ := upload("u1", largest); code != http.StatusCreated {
		t.Errorf("after the others finished: status = %d; want 201", code)
	}
}

func TestFileHandler_UploadOfUnknownLengthReservesTheLargestSize(t *testing.T) {
	var h *handler.FileHandler
	h = handler.NewFileHandler(&stubFileSvc{
		uploadTaskFile: func(context.Context, string, string, string, []byte) (*models.UploadedFile, error) {
			r, _ := taskUploadRequest(t, "mentee", []byte("%PDF"))
			w := httptest.NewRecorder()
			h.UploadTaskFile(w, r)
			if w.Code != http.StatusTooManyRequests {
				t.Errorf("status during a chunked upload = %d; want 429", w.Code)
			}
			return &models.UploadedFile{}, nil
		},
	}, &stubProgramSvc{})

	r, _ := taskUploadRequest(t, "mentee", []byte("%PDF"))
	r.ContentLength = -1
	w := httptest.NewRecorder()
	h.UploadTaskFile(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d; want 201: %s", w.Code, w.Body)
	}
}

func TestFileHandler_UploadTaskFile_BadBodies(t *testing.T) {
	h := handler.NewFileHandler(&stubFileSvc{
		uploadTaskFile: func(context.Context, string, string, string, []byte) (*models.UploadedFile, error) {
			t.Fatal("service must not be called")
			return nil, nil
		},
	}, &stubProgramSvc{})

	t.Run("not multipart", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/v1/tasks/t1/file-upload", strings.NewReader("%PDF"))
		r.Header.Set("Content-Type", "application/pdf")
		w := httptest.NewRecorder()
		h.UploadTaskFile(w, withPrincipal(requestWithChiParam(r, "id", "t1"), "mentee"))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d; want 400", w.Code)
		}
	})

	t.Run("missing file part", func(t *testing.T) {
		body, contentType := multipartBody(t, "attachment", "essay.pdf", []byte("%PDF"))
		r := httptest.NewRequest(http.MethodPost, "/v1/tasks/t1/file-upload", body)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		h.UploadTaskFile(w, withPrincipal(requestWithChiParam(r, "id", "t1"), "mentee"))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d; want 400", w.Code)
		}
	})

	t.Run("oversized boundary", func(t *testing.T) {
		boundary := strings.Repeat("b", 1<<19)
		body := strings.NewReader("--" + boundary + "\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\n%PDF\r\n--" + boundary + "--\r\n")
		size := body.Len()
		r := httptest.NewRequest(http.MethodPost, "/v1/tasks/t1/file-upload", body)
		r.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
		w := httptest.NewRecorder()
		h.UploadTaskFile(w, withPrincipal(requestWithChiParam(r, "id", "t1"), "mentee"))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Content-Type is too long") {
			t.Fatalf("status = %d, body = %s; want 400 for the Content-Type", w.Code, w.Body)
		}
		if body.Len() != size {
			t.Fatalf("read %d bytes; want the body untouched", size-body.Len())
		}
	})

	t.Run("oversized part headers are refused unparsed", func(t *testing.T) {
		for name, header := range map[string]string{
			"long file name":     "Content-Disposition: form-data; name=\"file\"; filename=\"" + strings.Repeat("a", 1<<20) + "\"\r\n",
			"many short headers": strings.Repeat("a:\r\n", 1<<18),
		} {
			body := strings.NewReader("--b\r\n" + header + "\r\n%PDF\r\n--b--\r\n")
			size := body.Len()
			r := httptest.NewRequest(http.MethodPost, "/v1/tasks/t1/file-upload", body)
			r.Header.Set("Content-Type", "multipart/form-data; boundary=b")
			w := httptest.NewRecorder()
			h.UploadTaskFile(w, withPrincipal(requestWithChiParam(r, "id", "t1"), "mentee"))
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "first 16 KB") {
				t.Errorf("%s: status = %d, body = %s; want 400 for the header size", name, w.Code, w.Body)
			}
			if read := size - body.Len(); read > 32<<10 {
				t.Errorf("%s: read %d bytes; want the body abandoned at the cap", name, read)
			}
		}
	})

	t.Run("truncated body", func(t *testing.T) {
		body, contentType := multipartBody(t, "file", "essay.pdf", []byte("%PDF"))
		truncated := bytes.NewReader(body.Bytes()[:body.Len()/2])
		r := httptest.NewRequest(http.MethodPost, "/v1/tasks/t1/file-upload", truncated)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		h.UploadTaskFile(w, withPrincipal(requestWithChiParam(r, "id", "t1"), "mentee"))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d; want 400", w.Code)
		}
	})

	t.Run("file over the cap", func(t *testing.T) {
		body, contentType := multipartBody(t, "file", "big.pdf", make([]byte, service.MaxTaskFileBytes+1))
		r := httptest.NewRequest(http.MethodPost, "/v1/tasks/t1/file-upload", body)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		h.UploadTaskFile(w, withPrincipal(requestWithChiParam(r, "id", "t1"), "mentee"))
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d; want 413", w.Code)
		}
	})
}

func TestFileHandler_DownloadTaskFile(t *testing.T) {
	modified := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	var gotRange string
	h := handler.NewFileHandler(&stubFileSvc{
		downloadTaskFile: func(_ context.Context, _, _, byteRange string) (*domain.StoredObject, string, error) {
			gotRange = byteRange
			return &domain.StoredObject{
				Body:          io.NopCloser(strings.NewReader("PDF")),
				ContentType:   "application/pdf",
				CacheControl:  "private, no-store",
				ContentLength: 3,
				ContentRange:  "bytes 0-2/10",
				ETag:          `"abc"`,
				LastModified:  modified,
			}, "essay.pdf", nil
		},
	}, &stubProgramSvc{})

	r := httptest.NewRequest(http.MethodGet, "/v1/tasks/t1/file-download", nil)
	r.Header.Set("Range", "bytes=0-2")
	w := httptest.NewRecorder()
	h.DownloadTaskFile(w, withPrincipal(requestWithChiParam(r, "id", "t1"), "reviewer"))

	if w.Code != http.StatusPartialContent {
		t.Fatalf("status = %d; want 206", w.Code)
	}
	if gotRange != "bytes=0-2" {
		t.Fatalf("range = %q", gotRange)
	}
	for header, want := range map[string]string{
		"Content-Type":           "application/pdf",
		"Cache-Control":          "private, no-store",
		"Content-Disposition":    "attachment; filename=essay.pdf",
		"Content-Range":          "bytes 0-2/10",
		"Content-Length":         "3",
		"X-Content-Type-Options": "nosniff",
		"Last-Modified":          modified.Format(http.TimeFormat),
	} {
		if got := w.Header().Get(header); got != want {
			t.Errorf("%s = %q; want %q", header, got, want)
		}
	}
	if w.Body.String() != "PDF" {
		t.Fatalf("body = %q", w.Body.String())
	}

	// A multi-range request is served whole rather than forwarded.
	r = httptest.NewRequest(http.MethodGet, "/v1/tasks/t1/file-download", nil)
	r.Header.Set("Range", "bytes=0-1,4-5")
	h.DownloadTaskFile(httptest.NewRecorder(), withPrincipal(requestWithChiParam(r, "id", "t1"), "reviewer"))
	if gotRange != "" {
		t.Fatalf("multi-range forwarded as %q; want none", gotRange)
	}
}

func TestFileHandler_DownloadTaskFile_MapsErrors(t *testing.T) {
	for err, want := range map[error]int{
		domain.ErrFileNotFound:        http.StatusNotFound,
		domain.ErrForbidden:           http.StatusForbidden,
		domain.ErrRangeNotSatisfiable: http.StatusRequestedRangeNotSatisfiable,
		domain.ErrUpstreamUnavailable: http.StatusServiceUnavailable,
	} {
		h := handler.NewFileHandler(&stubFileSvc{
			downloadTaskFile: func(context.Context, string, string, string) (*domain.StoredObject, string, error) {
				return nil, "", err
			},
		}, &stubProgramSvc{})
		r := httptest.NewRequest(http.MethodGet, "/v1/tasks/t1/file-download", nil)
		w := httptest.NewRecorder()
		h.DownloadTaskFile(w, withPrincipal(requestWithChiParam(r, "id", "t1"), "u1"))
		if w.Code != want {
			t.Errorf("%v: status = %d; want %d", err, w.Code, want)
		}
	}
}
