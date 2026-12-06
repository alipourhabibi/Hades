package goproxy

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	registryv1 "github.com/alipourhabibi/Hades/api/gen/api/registry/v1"
	"github.com/alipourhabibi/Hades/internal/hades/storage/db/sdkjob"
	sdkstorage "github.com/alipourhabibi/Hades/internal/sdk/storage"
)

// batchBackend is a fakeBackend that also reads many keys in one call.
type batchBackend struct {
	*fakeBackend
	readCalls int
	failAfter int // 0 means never
}

func (b *batchBackend) ReadFiles(_ context.Context, prefix string, rels []string, fn func(string, []byte) error) error {
	b.readCalls++
	for i, r := range rels {
		if b.failAfter > 0 && i == b.failAfter {
			return errors.New("stream broke")
		}
		c, ok := b.files[prefix+"/"+r]
		if !ok {
			return sdkstorage.ErrNotFound
		}
		if err := fn(r, c); err != nil {
			return err
		}
	}
	return nil
}

var _ sdkstorage.FileReader = (*batchBackend)(nil)

func zipFiles() map[string][]byte {
	return map[string][]byte{
		"alice/mymod/abcdef123456/go/a.pb.go":     []byte("package a"),
		"alice/mymod/abcdef123456/go/sub/c.pb.go": []byte("package c"),
		"alice/mymod/abcdef123456/go/go.mod":      []byte("module example.com/x"),
	}
}

func serveZip(t *testing.T, backend sdkstorage.Backend) *httptest.ResponseRecorder {
	t.Helper()
	commit := &registryv1.Commit{
		Id: "c-1", ModuleId: "mod-1", CommitHash: "abcdef123456", CreateTime: timestamppb.Now(),
		Module: &registryv1.Module{Id: "mod-1", Name: "alice/mymod"},
	}
	h := newZipHandler(t, backend, commit)
	h.sdkJobDB = &stubSDKJobs{job: &sdkjob.SDKJob{ID: "job-1"}}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/go/x/@v/v0.0.0-20240101000000-abcdef123456.zip", nil)
	h.handleZip(rec, r, &registryv1.Module{Id: "mod-1", Name: "alice/mymod"},
		"example.com/gen/go/alice/mymod", "v0.0.0-20240101000000-abcdef123456")
	return rec
}

func unzip(t *testing.T, body []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	require.NoError(t, err)
	got := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		require.NoError(t, err)
		c, err := io.ReadAll(rc)
		require.NoError(t, err)
		_ = rc.Close()
		got[f.Name] = string(c)
	}
	return got
}

// A backend that reads in batches builds the same zip as the per-file loop,
// with one call and no GetFile.
func TestHandleZip_UsesFileReader(t *testing.T) {
	loop := serveZip(t, &fakeBackend{files: zipFiles()})
	require.Equal(t, http.StatusOK, loop.Code)

	b := &batchBackend{fakeBackend: &fakeBackend{files: zipFiles()}}
	batch := serveZip(t, b)
	require.Equal(t, http.StatusOK, batch.Code)

	assert.Equal(t, 1, b.readCalls)
	assert.Zero(t, b.getFileCalls)
	assert.Equal(t, unzip(t, loop.Body.Bytes()), unzip(t, batch.Body.Bytes()))
}

// A failure part way leaves the zip unclosed, as the loop does, so the
// client gets an archive it rejects rather than a short module.
func TestHandleZip_FileReaderFailureTruncates(t *testing.T) {
	b := &batchBackend{fakeBackend: &fakeBackend{files: zipFiles()}, failAfter: 1}
	rec := serveZip(t, b)
	body := rec.Body.Bytes()
	_, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	assert.Error(t, err, "a zip with no central directory must not open")
}
