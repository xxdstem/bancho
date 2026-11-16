package lazer

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxAvatarSize = 4 << 20

type avatarEntry struct {
	data []byte
	contentType string
	expires time.Time
}

type avatarService struct {
	mu sync.Mutex
	cache map[int64]avatarEntry
	cacheBytes int
	client *http.Client
	slots chan struct{}
}

func newAvatarService()*avatarService{
	return &avatarService{cache:map[int64]avatarEntry{},slots:make(chan struct{},8),client:&http.Client{
		Timeout:5*time.Second,
		CheckRedirect:func(r *http.Request,via []*http.Request)error{
			if len(via)>=3||r.URL.Scheme!="https"{return http.ErrUseLastResponse}
			return nil
		},
	}}
}

func(s *Server)decorateUser(user *User){
	user.AvatarURL=s.config.PublicURL+"/avatars/"+idKey(user.ID)
	if user.CoverURL==""{user.CoverURL=s.config.PublicURL+"/assets/default-avatar.png"}
	user.IsOnline=s.realtime.isOnline(user.ID)
}

func(s *Server)serveUserAvatar(w http.ResponseWriter,r *http.Request){
	if r.Method!=http.MethodGet&&r.Method!=http.MethodHead{methodError(w,"GET, HEAD");return}
	id,ok:=positiveID(strings.TrimPrefix(r.URL.Path,"/avatars/"))
	if !ok||id>2147483647{apiError(w,404,"Avatar not found.");return}
	ctx,cancel:=context.WithTimeout(r.Context(),6*time.Second)
	defer cancel()
	entry:=s.avatars.get(ctx,id)
	if len(entry.data)==0{
		serveAvatar(w,r)
		// Retry transient upstream failures sooner than the static fallback URL.
		w.Header().Set("Cache-Control","public, max-age=60")
		return
	}
	w.Header().Set("Content-Type",entry.contentType)
	w.Header().Set("Content-Length",strconv.Itoa(len(entry.data)))
	w.Header().Set("Cache-Control","public, max-age=3600")
	if r.Method==http.MethodGet{w.Write(entry.data)}
}

func(a *avatarService)get(ctx context.Context,id int64)avatarEntry{
	now:=time.Now()
	a.mu.Lock()
	entry,ok:=a.cache[id]
	a.mu.Unlock()
	if ok&&now.Before(entry.expires){return entry}
	select{case a.slots<-struct{}{}:defer func(){<-a.slots}();case <-ctx.Done():return avatarEntry{}}
	// Recheck after waiting for the upstream concurrency limit.
	a.mu.Lock();entry,ok=a.cache[id];a.mu.Unlock()
	if ok&&time.Now().Before(entry.expires){return entry}
	entry=avatarEntry{expires:time.Now().Add(time.Minute)}
	request,err:=http.NewRequestWithContext(ctx,http.MethodGet,"https://a.gatari.pw/"+idKey(id),nil)
	if err==nil{
		// Build a fresh request: the incoming client's token/cookies stay local.
		response,fetchErr:=a.client.Do(request)
		if fetchErr==nil{
			defer response.Body.Close()
			if response.StatusCode==http.StatusOK{
				data,readErr:=io.ReadAll(io.LimitReader(response.Body,maxAvatarSize+1))
				if readErr==nil&&len(data)>0&&len(data)<=maxAvatarSize{
					contentType:=http.DetectContentType(data)
					switch contentType{case "image/png","image/jpeg","image/gif","image/webp":
						entry=avatarEntry{data:data,contentType:contentType,expires:time.Now().Add(time.Hour)}
					}
				}
			}
		}
	}
	if ctx.Err()!=nil{return entry}
	a.mu.Lock();defer a.mu.Unlock()
	if previous,exists:=a.cache[id];exists{a.cacheBytes-=len(previous.data);delete(a.cache,id)}
	for len(a.cache)>=256||a.cacheBytes+len(entry.data)>16<<20{
		var oldestID int64;var oldest time.Time
		for candidate,cached:=range a.cache{if oldest.IsZero()||cached.expires.Before(oldest){oldestID,oldest=candidate,cached.expires}}
		if oldest.IsZero(){break}
		a.cacheBytes-=len(a.cache[oldestID].data);delete(a.cache,oldestID)
	}
	a.cache[id]=entry;a.cacheBytes+=len(entry.data)
	return entry
}
