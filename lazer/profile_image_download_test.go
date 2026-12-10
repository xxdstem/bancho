package lazer

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestRangedProfileImageRetriesRangeAndReturnsCompleteImage(t *testing.T) {
	image := bytes.Repeat([]byte{0xff, 0xd8, 0xff}, profileImageChunkSize)
	retryRange := fmt.Sprintf("bytes=%d-%d", profileImageChunkSize, 2*profileImageChunkSize-1)
	var middleRequests int32
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == retryRange && atomic.AddInt32(&middleRequests, 1) == 1 {
			http.Error(w, "try again", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("ETag", `"avatar"`)
		http.ServeContent(w, r, "avatar.jpg", time.Time{}, bytes.NewReader(image))
	}))
	defer cdn.Close()

	data, err := downloadRangedProfileImage(context.Background(), cdn.URL)
	if err != nil || !bytes.Equal(data, image) || atomic.LoadInt32(&middleRequests) != 2 {
		t.Fatalf("downloaded %d of %d bytes, middle range requests %d, error %v", len(data), len(image), atomic.LoadInt32(&middleRequests), err)
	}
}
