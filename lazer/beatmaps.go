package lazer

import (
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (s *Server) beatmaps(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 1 && parts[0] == "beatmaps" && r.Method == http.MethodGet {
		ids := r.URL.Query()["ids[]"]
		if len(ids) > 50 {
			apiError(w, 422, "At most 50 beatmaps per request.")
			return
		}
		maps := []Beatmap{}
		for _, value := range ids {
			id, ok := positiveID(value)
			if !ok {
				apiError(w, 422, "Invalid beatmap ID.")
				return
			}
			beatmap, err := s.repo.Beatmap(r.Context(), BeatmapLookup{ID: id})
			if err == ErrNotFound {
				continue
			}
			if err != nil {
				s.respondError(w, err)
				return
			}
			maps = append(maps, beatmap)
		}
		writeJSON(w, 200, map[string]any{"beatmaps": maps})
		return
	}
	if len(parts) < 2 {
		apiError(w, 404, "Beatmap not found.")
		return
	}
	if parts[0] == "beatmapsets" && parts[1] == "search" {
		if r.Method != http.MethodGet || len(parts) != 2 {
			methodError(w, "GET")
			return
		}
		s.search(w, r)
		return
	}
	if parts[1] == "lookup" && len(parts) == 2 {
		if r.Method != http.MethodGet {
			methodError(w, "GET")
			return
		}
		q := r.URL.Query()
		id, _ := positiveID(q.Get("id"))
		if parts[0] == "beatmapsets" {
			id, _ = positiveID(q.Get("beatmap_id"))
		}
		beatmap, err := s.repo.Beatmap(r.Context(), BeatmapLookup{ID: id, Checksum: q.Get("checksum"), Filename: q.Get("filename")})
		if err != nil {
			s.respondError(w, err)
			return
		}
		if parts[0] == "beatmaps" {
			writeJSON(w, 200, beatmap)
			return
		}
		set, err := s.repo.Beatmapset(r.Context(), beatmap.SetID)
		if err != nil {
			s.respondError(w, err)
			return
		}
		writeJSON(w, 200, set)
		return
	}
	id, ok := positiveID(parts[1])
	if !ok {
		apiError(w, 404, "Invalid beatmap ID.")
		return
	}
	if parts[0] == "beatmaps" && len(parts) >= 3 && parts[2] == "solo" {
		s.solo(w, r, id, parts)
		return
	}
	if parts[0] == "beatmaps" && len(parts) >= 3 && (parts[2] == "scores" || parts[2] == "solo-scores") {
		s.beatmapScores(w, r, id, parts)
		return
	}
	if parts[0] == "beatmapsets" && len(parts) == 3 && parts[2] == "favourites" {
		s.favourite(w, r, id)
		return
	}
	if r.Method != http.MethodGet {
		methodError(w, "GET")
		return
	}
	if parts[0] == "beatmapsets" && len(parts) == 3 && parts[2] == "download" {
		s.download(w, r, id)
		return
	}
	if len(parts) != 2 {
		apiError(w, 404, "Unknown beatmap endpoint.")
		return
	}
	if parts[0] == "beatmaps" {
		beatmap, err := s.repo.Beatmap(r.Context(), BeatmapLookup{ID: id})
		if err != nil {
			s.respondError(w, err)
			return
		}
		writeJSON(w, 200, beatmap)
		return
	}
	set, err := s.repo.Beatmapset(r.Context(), id)
	if err != nil {
		s.respondError(w, err)
		return
	}
	favourites, err := s.favourites(r, current(r).Account.ID)
	if err != nil {
		s.respondError(w, err)
		return
	}
	for _, favourite := range favourites {
		if favourite == id {
			set.HasFavourited = true
			break
		}
	}
	writeJSON(w, 200, set)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	mode := -1
	if q.Get("m") != "" && q.Get("m") != "-1" {
		var ok bool
		mode, ok = parseMode(q.Get("m"), -1)
		if !ok {
			apiError(w, 422, "Unknown ruleset.")
			return
		}
	}
	if len(q.Get("q")) > 256 {
		apiError(w, 422, "Search query is too long.")
		return
	}
	after := int64(0)
	if cursor := q.Get("cursor[after]"); cursor != "" {
		var ok bool
		after, ok = positiveID(cursor)
		if !ok {
			apiError(w, 422, "Invalid search cursor.")
			return
		}
	} else if cursor := q.Get("cursor_string"); cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(cursor)
		var ok bool
		after, ok = positiveID(string(decoded))
		if err != nil || !ok {
			apiError(w, 422, "Invalid search cursor.")
			return
		}
	}
	result, err := s.repo.Search(r.Context(), Search{Query: strings.TrimSpace(q.Get("q")), Mode: mode, Status: q.Get("s"), After: after, Limit: 50})
	if err != nil {
		s.respondError(w, err)
		return
	}
	writeJSON(w, 200, result)
}

func (s *Server) favourite(w http.ResponseWriter, r *http.Request, id int64) {
	if r.Method != http.MethodPost {
		methodError(w, "POST")
		return
	}
	if _, err := s.repo.Beatmapset(r.Context(), id); err != nil {
		s.respondError(w, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		apiError(w, 400, "Malformed favourite request.")
		return
	}
	action := r.FormValue("action")
	if action != "favourite" && action != "unfavourite" {
		apiError(w, 422, "Invalid favourite action.")
		return
	}
	err := s.state.update(func(data *stateData) error {
		key := idKey(current(r).Account.ID)
		if data.Favourites[key] == nil {
			data.Favourites[key] = map[string]bool{}
		}
		data.Favourites[key][idKey(id)] = action == "favourite"
		return nil
	})
	if err != nil {
		s.respondError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) download(w http.ResponseWriter, r *http.Request, id int64) {
	if _, err := s.repo.Beatmapset(r.Context(), id); err != nil {
		s.respondError(w, err)
		return
	}
	if s.config.BeatmapDirectory != "" {
		file, err := os.Open(filepath.Join(s.config.BeatmapDirectory, idKey(id)+".osz"))
		if err == nil {
			defer file.Close()
			info, err := file.Stat()
			if err != nil {
				s.respondError(w, err)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%d.osz\"", id))
			http.ServeContent(w, r, info.Name(), info.ModTime(), file)
			return
		}
		if !os.IsNotExist(err) {
			s.respondError(w, err)
			return
		}
	}
	if s.config.DownloadBaseURL == "" {
		apiError(w, 503, "Beatmap archive is unavailable. Configure beatmap_directory or download_base_url.")
		return
	}
	// A new request deliberately excludes the client's bearer token and cookies.
	upstreamURL := strings.TrimRight(s.config.DownloadBaseURL, "/") + "/" + idKey(id)
	if r.URL.Query().Get("noVideo") == "1" {
		upstreamURL += "?noVideo=1"
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstreamURL, nil)
	if err != nil {
		s.respondError(w, err)
		return
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	response, err := client.Do(req)
	if err != nil {
		apiError(w, 502, "Could not fetch beatmap archive.")
		return
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		apiError(w, 502, "Beatmap archive source returned an error.")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%d.osz\"", id))
	if response.ContentLength >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(response.ContentLength, 10))
	}
	io.Copy(w, response.Body)
}

func serveAvatar(w http.ResponseWriter, r *http.Request, cacheControl string) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", cacheControl)
	if r.Method == http.MethodHead {
		return
	}
	avatar := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			avatar.Set(x, y, color.RGBA{42, 34, 52, 255})
			if (x-32)*(x-32)+(y-32)*(y-32) < 22*22 {
				avatar.Set(x, y, color.RGBA{225, 92, 154, 255})
			}
		}
	}
	png.Encode(w, avatar)
}
