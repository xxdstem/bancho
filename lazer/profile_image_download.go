package lazer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const profileImageChunkSize = 16 << 10

var (
	rangedProfileImageClient = newRangedProfileImageClient()
	errProfileImageNotFound  = errors.New("profile image not found")
)

type profileImageChunk struct {
	data  []byte
	total int
	etag  string
}

func downloadRangedProfileImage(ctx context.Context, upstream string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var data []byte
	var total int
	var etag string
	for {
		var chunk profileImageChunk
		var err error
		for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
			chunk, err = fetchProfileImageChunk(ctx, upstream, len(data), etag)
			if err == nil || errors.Is(err, errProfileImageNotFound) {
				break
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		if total == 0 {
			total, etag = chunk.total, chunk.etag
			data = make([]byte, 0, total)
		} else if total != chunk.total || etag != chunk.etag {
			return nil, errors.New("profile image changed during download")
		}
		data = append(data, chunk.data...)
		if len(data) == total {
			return data, nil
		}
	}
}

func fetchProfileImageChunk(ctx context.Context, upstream string, offset int, etag string) (profileImageChunk, error) {
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream, nil)
	if err != nil {
		return profileImageChunk{}, err
	}
	// Some connections to the CDN stall on larger responses. Keep each range
	// below the observed cutoff and use a separate connection for each request.
	last := offset + profileImageChunkSize - 1
	req.Close = true
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, last))
	if etag != "" && etag[0] == '"' {
		req.Header.Set("If-Match", etag)
	}
	res, err := rangedProfileImageClient.Do(req)
	if err != nil {
		return profileImageChunk{}, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound && offset == 0 {
		return profileImageChunk{}, errProfileImageNotFound
	}
	if res.StatusCode == http.StatusOK && offset == 0 {
		body, err := io.ReadAll(io.LimitReader(res.Body, maxProfileImageSize+1))
		if err != nil || len(body) == 0 || len(body) > maxProfileImageSize {
			return profileImageChunk{}, errors.New("incomplete or oversized profile image response")
		}
		return profileImageChunk{data: body, total: len(body), etag: res.Header.Get("ETag")}, nil
	}
	if res.StatusCode != http.StatusPartialContent {
		return profileImageChunk{}, fmt.Errorf("Gatari returned HTTP %d", res.StatusCode)
	}
	var first, end, total int
	_, err = fmt.Sscanf(res.Header.Get("Content-Range"), "bytes %d-%d/%d", &first, &end, &total)
	if err != nil || first != offset || end < first || end > last || end >= total || total > maxProfileImageSize || (end < last && end != total-1) {
		return profileImageChunk{}, errors.New("invalid profile image Content-Range")
	}
	length := end - first + 1
	body, err := io.ReadAll(io.LimitReader(res.Body, int64(length+1)))
	if err != nil || len(body) != length {
		return profileImageChunk{}, errors.New("incomplete profile image range")
	}
	return profileImageChunk{data: body, total: total, etag: res.Header.Get("ETag")}, nil
}
