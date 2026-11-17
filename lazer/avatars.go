package lazer

func (s *Server) decorateUser(user *User) {
	user.AvatarURL = "https://a.ppy.sh/" + idKey(user.ID)
	if user.CoverURL == "" {
		user.CoverURL = s.config.PublicURL + "/assets/default-avatar.png"
	}
	user.IsOnline = s.realtime.isOnline(user.ID)
}
