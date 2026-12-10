package lazer

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	avatarPath            = "/avatars/"
	profileCoverPath      = "/profile-covers/"
	defaultAvatarPath     = "/assets/default-avatar.png"
	standardCoverPath     = "/static/images/covers/"
	gatariAvatarHost      = "a.gatari.pw"
	gatariCustomCoverHost = "storage.gatari.pw"
	gatariSiteHost        = "osugatari.ru"
	maxProfileImageSize   = 8 << 20
	avatarURLVersion      = "?v=2"
)

var profileImageClient = &http.Client{
	Timeout: 5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (s *Server) decorateUser(user *User) {
	user.AvatarURL = s.config.PublicURL + defaultAvatarPath
	if user.ID != TestUserID {
		// Refresh textures that lazer previously cached as placeholder images.
		user.AvatarURL = s.config.PublicURL + avatarPath + idKey(user.ID) + avatarURLVersion
	}
	user.CoverURL = profileCoverURL(s.config.PublicURL, user.CoverURL)
	user.IsOnline = s.realtime.isOnline(user.ID)
}

func profileCoverURL(publicURL, cover string) string {
	fallback := publicURL + defaultAvatarPath
	source, err := url.Parse(cover)
	if err != nil || source.User != nil || source.Port() != "" || (source.Scheme != "http" && source.Scheme != "https") {
		return fallback
	}
	host := strings.ToLower(source.Hostname())
	if strings.HasSuffix(host, ".ppy.sh") {
		return source.String()
	}
	file := path.Base(source.Path)
	var variant string
	switch {
	case host == gatariCustomCoverHost && source.Path == "/"+file:
		variant = "custom"
	case host == gatariSiteHost && source.Path == standardCoverPath+file:
		variant = "standard"
	default:
		return fallback
	}
	if !isCoverFile(file) {
		return fallback
	}
	coverPath := url.URL{Path: profileCoverPath + variant + "/" + file, RawQuery: source.RawQuery}
	return publicURL + coverPath.String()
}

func isCoverFile(file string) bool {
	if file != path.Base(file) || strings.Contains(file, `\`) {
		return false
	}
	switch strings.ToLower(path.Ext(file)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp":
		return true
	default:
		return false
	}
}

func profileImageUpstream(requestPath, rawQuery string) (url.URL, bool) {
	if strings.HasPrefix(requestPath, avatarPath) {
		id, ok := positiveID(strings.TrimPrefix(requestPath, avatarPath))
		return url.URL{Scheme: "https", Host: gatariAvatarHost, Path: "/" + idKey(id)}, ok
	}
	variant, file, ok := strings.Cut(strings.TrimPrefix(requestPath, profileCoverPath), "/")
	if !ok || !isCoverFile(file) {
		return url.URL{}, false
	}
	switch variant {
	case "custom":
		return url.URL{Scheme: "https", Host: gatariCustomCoverHost, Path: "/" + file, RawQuery: rawQuery}, true
	case "standard":
		return url.URL{Scheme: "https", Host: gatariSiteHost, Path: standardCoverPath + file, RawQuery: rawQuery}, true
	default:
		return url.URL{}, false
	}
}

func serveProfileImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		methodError(w, "GET, HEAD")
		return
	}
	if r.URL.Path == defaultAvatarPath {
		serveAvatar(w, r, "public, max-age=86400")
		return
	}
	upstream, ok := profileImageUpstream(r.URL.Path, r.URL.RawQuery)
	if !ok {
		apiError(w, http.StatusNotFound, "Image not found.")
		return
	}
	var data []byte
	var contentType string
	if upstream.Host == gatariAvatarHost || upstream.Host == gatariCustomCoverHost {
		var err error
		data, err = downloadRangedProfileImage(r.Context(), upstream.String())
		contentType = profileImageType(data)
		if err == nil && contentType == "" {
			err = errors.New("unsupported profile image format")
		}
		if err != nil && !errors.Is(err, errProfileImageNotFound) {
			log.Printf("lazer: profile image unavailable host=%q path=%q", upstream.Host, upstream.Path)
			apiError(w, http.StatusBadGateway, "Image could not be fetched.")
			return
		}
	} else {
		data, contentType = fetchProfileImage(r.Context(), upstream.String())
	}
	if data == nil {
		serveAvatar(w, r, "public, max-age=60")
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "public, max-age=3600")
	if r.Method == http.MethodGet {
		w.Write(data)
	}
}

func fetchProfileImage(ctx context.Context, upstream string) ([]byte, string) {
	// Build a new request so that the client's credentials stay on Bancho.
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream, nil)
	if err != nil {
		return nil, ""
	}
	response, err := profileImageClient.Do(request)
	if err != nil {
		return nil, ""
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > maxProfileImageSize {
		return nil, ""
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxProfileImageSize+1))
	if err != nil || len(data) > maxProfileImageSize {
		return nil, ""
	}
	if contentType := profileImageType(data); contentType != "" {
		return data, contentType
	}
	return nil, ""
}

func profileImageType(data []byte) string {
	contentType := http.DetectContentType(data)
	switch contentType {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return contentType
	default:
		return ""
	}
}

func newRangedProfileImageClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxConnsPerHost = 8
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}}
	return &http.Client{Transport: transport, CheckRedirect: profileImageClient.CheckRedirect}
}
