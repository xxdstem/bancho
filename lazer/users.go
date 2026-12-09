package lazer

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
)

func (s *Server) users(w http.ResponseWriter, r *http.Request, parts []string) {
	owner := current(r).Account.ID
	if parts[0] == "me" && len(parts) == 2 && parts[1] == "options" {
		if r.Method != http.MethodPut {
			methodError(w, "PUT")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		var input struct {
			User struct {
				PMFriendsOnly *bool `json:"pm_friends_only"`
			} `json:"user"`
		}
		if err := decodeJSON(r, &input); err != nil {
			apiError(w, 400, "Malformed user options.")
			return
		}
		if input.User.PMFriendsOnly != nil {
			if err := s.state.update(func(data *stateData) error {
				data.Options[idKey(owner)] = UserOptions{PMFriendsOnly: *input.User.PMFriendsOnly}
				return nil
			}); err != nil {
				s.respondError(w, err)
				return
			}
		}
		u, err := s.user(r.Context(), owner, 0)
		if err != nil {
			s.respondError(w, err)
			return
		}
		writeJSON(w, 200, u)
		return
	}
	if r.Method != http.MethodGet {
		methodError(w, "GET")
		return
	}
	if parts[0] == "me" && len(parts) == 2 && parts[1] == "beatmapset-favourites" {
		ids, err := s.favourites(r, owner)
		if err != nil {
			s.respondError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"beatmapset_ids": ids})
		return
	}
	if parts[0] == "users" && (len(parts) == 1 || (len(parts) == 2 && parts[1] == "lookup")) {
		ids := r.URL.Query()["ids[]"]
		if len(ids) > 50 {
			apiError(w, 422, "At most 50 user IDs can be looked up.")
			return
		}
		mode, ok := parseMode(r.URL.Query().Get("ruleset_id"), 0)
		if !ok {
			apiError(w, 422, "Unknown ruleset.")
			return
		}
		users := []User{}
		for _, value := range ids {
			id, ok := positiveID(value)
			if !ok {
				apiError(w, 422, "Invalid user ID.")
				return
			}
			u, err := s.user(r.Context(), id, mode)
			if err == ErrNotFound {
				continue
			}
			if err != nil {
				s.respondError(w, err)
				return
			}
			if u.IsActive {
				users = append(users, u)
			}
		}
		writeJSON(w, 200, map[string]any{"users": users})
		return
	}
	id, modeIndex := owner, 1
	if parts[0] == "users" {
		if len(parts) < 2 {
			apiError(w, 404, "User not found.")
			return
		}
		modeIndex = 2
		parsed, ok := positiveID(parts[1])
		if ok && r.URL.Query().Get("key") != "username" {
			id = parsed
		} else {
			account, err := s.repo.AccountByName(r.Context(), parts[1])
			if err != nil {
				s.respondError(w, err)
				return
			}
			id = account.ID
		}
		if len(parts) == 4 && parts[2] == "scores" {
			s.userScores(w, r, id, parts[3])
			return
		}
	}
	if len(parts) > modeIndex+1 {
		apiError(w, 404, "Unknown user endpoint.")
		return
	}
	modeName := ""
	if len(parts) > modeIndex {
		modeName = parts[modeIndex]
	}
	mode, ok := parseMode(modeName, 0)
	if !ok {
		apiError(w, 422, "Unknown ruleset.")
		return
	}
	u, err := s.user(r.Context(), id, mode)
	if err != nil {
		s.respondError(w, err)
		return
	}
	if !u.IsActive && id != owner {
		apiError(w, 404, "User not found.")
		return
	}
	if err := s.repo.AddUserRanks(r.Context(), &u, mode); err != nil {
		s.respondError(w, err)
		return
	}
	writeJSON(w, 200, u)
}

func (s *Server) favourites(r *http.Request, id int64) ([]int64, error) {
	ids, err := s.repo.Favourites(r.Context(), id)
	if err != nil {
		return nil, err
	}
	all := make(map[string]bool, len(ids))
	for _, target := range ids {
		all[idKey(target)] = true
	}
	for target, favourite := range s.state.favouriteOverrides(id) {
		all[target] = favourite
	}
	result := []int64{}
	for key, favourite := range all {
		if favourite {
			target, _ := strconv.ParseInt(key, 10, 64)
			result = append(result, target)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result, nil
}

func (s *Server) mergedRelations(r *http.Request, id int64, kind string) ([]Relation, error) {
	all := map[string]Relation{}
	if kind == "friend" {
		base, err := s.repo.Friends(r.Context(), id)
		if err != nil {
			return nil, err
		}
		for _, relation := range base {
			all[idKey(relation.TargetID)] = relation
		}
	}
	for target, relation := range s.state.relationOverrides(id) {
		if relation != kind {
			delete(all, target)
			continue
		}
		targetID, _ := strconv.ParseInt(target, 10, 64)
		all[target] = Relation{TargetID: targetID, Type: kind}
	}
	result := []Relation{}
	for _, relation := range all {
		result = append(result, relation)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].TargetID < result[j].TargetID })
	return result, nil
}

func (s *Server) relations(w http.ResponseWriter, r *http.Request, parts []string) {
	id := current(r).Account.ID
	kind := strings.TrimSuffix(parts[0], "s")
	if r.Method == http.MethodGet && len(parts) == 1 {
		result, err := s.mergedRelations(r, id, kind)
		if err != nil {
			s.respondError(w, err)
			return
		}
		writeJSON(w, 200, result)
		return
	}
	var target int64
	var ok bool
	if r.Method == http.MethodPost && len(parts) == 1 {
		target, ok = positiveID(r.URL.Query().Get("target"))
	} else if r.Method == http.MethodDelete && len(parts) == 2 {
		target, ok = positiveID(parts[1])
	} else {
		methodError(w, "GET, POST, DELETE")
		return
	}
	if !ok || target == id {
		apiError(w, 422, "Invalid target user.")
		return
	}
	a, err := s.repo.AccountByID(r.Context(), target)
	if err != nil {
		s.respondError(w, err)
		return
	}
	if a.Privileges&3 != 3 {
		apiError(w, 404, "User not found.")
		return
	}
	if err := s.state.update(func(data *stateData) error {
		if data.Relations[idKey(id)] == nil {
			data.Relations[idKey(id)] = map[string]string{}
		}
		relation := kind
		if r.Method == http.MethodDelete {
			relation = "none"
		}
		data.Relations[idKey(id)][idKey(target)] = relation
		return nil
	}); err != nil {
		s.respondError(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(204)
		return
	}
	u, err := s.user(r.Context(), target, 0)
	if err != nil {
		s.respondError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"relation": Relation{TargetID: target, Type: kind, Target: &u}, "user": u})
}
