package userPackets

import (
	"bancho/common"
	"bancho/packets"
)

func UserData(user *common.User) packets.FinalPacket {
	packetData := []packets.Packet{
		{Data: user.ID, Type: packets.SINT32},
		{Data: user.Name, Type: packets.STRING},
		{Data: 27, Type: packets.BYTE},
		{Data: 56, Type: packets.BYTE},
		{Data: 0, Type: packets.BYTE},
		{Data: 0.0, Type: packets.FLOAT},
		{Data: 0.0, Type: packets.FLOAT},
		{Data: 0, Type: packets.UINT32}, //rank?
	}
	return packets.MakePacket(83, packetData)
}

func OnlinePlayers() packets.FinalPacket {
	users := make([]int32, len(common.Sessions)+1)
	users[0] = 999
	i := 1
	for _, sess := range common.CopySessions() {
		if sess != nil && sess.User.ID != 0 {
			if i >= len(users) {
				users = append(users, sess.User.ID)
			} else {
				users[i] = sess.User.ID
			}
			i++
		}
	}
	return packets.MakePacket(96, []packets.Packet{{Data: users[:i], Type: packets.INT_LIST}})
}

func UserDataFull(user *common.User) packets.FinalPacket {
	packetData := []packets.Packet{
		{Data: user.ID, Type: packets.SINT32},
		{Data: user.Status.Status, Type: packets.BYTE},       //a id
		{Data: user.Status.Text, Type: packets.STRING},       //a text
		{Data: user.Status.MD5, Type: packets.STRING},        //a md5
		{Data: user.Status.Mods, Type: packets.SINT32},       //mods
		{Data: user.Stats.Mode, Type: packets.BYTE},          //gm
		{Data: user.Status.BeatmapID, Type: packets.SINT32},  //bid
		{Data: user.Stats.RankedScore, Type: packets.UINT64}, // rankedscore
		{Data: user.Stats.Accuracy, Type: packets.FLOAT},     //accuracy
		{Data: user.Stats.PlayCount, Type: packets.UINT32},   // playcount
		{Data: user.Stats.TotalScore, Type: packets.UINT64},  // totalScore
		{Data: user.Stats.Rank, Type: packets.UINT32},        // gameRank
		{Data: user.Stats.PP, Type: packets.UINT16},          // pp

	}
	return packets.MakePacket(11, packetData)
}

func ChannelJoin(ch *common.Channel) packets.FinalPacket {
	return packets.MakePacket(64, []packets.Packet{
		{Data: ch.ClientName, Type: packets.STRING},
	})
}

func ChannelInfo(ch *common.Channel) packets.FinalPacket {
	return packets.MakePacket(65, []packets.Packet{
		{Data: ch.Name, Type: packets.STRING},
		{Data: ch.Description, Type: packets.STRING},
		{Data: ch.Stream.Clients(), Type: packets.UINT16},
	})
}

func MatchDataFull(m *common.Match, packetID uint16, censored bool) packets.FinalPacket {
	var password string
	if censored && m.Password != "" {
		password = "redacted"
	} else {
		password = m.Password
	}
	pack := []packets.Packet{
		{Data: uint16(m.ID), Type: packets.UINT16},
		{Data: byte(0), Type: packets.BYTE}, // m.InProgress
		{Data: byte(0), Type: packets.BYTE},
		{Data: uint32(m.Settings.Mods), Type: packets.UINT32},
		{Data: m.Name, Type: packets.STRING},
		{Data: password, Type: packets.STRING},
		{Data: m.Beatmap.Name, Type: packets.STRING},
		{Data: m.Beatmap.ID, Type: packets.UINT32},
		{Data: m.Beatmap.MD5, Type: packets.STRING},
	}
	for _, slot := range m.Players {
		pack = append(pack, packets.Packet{Data: slot.Status, Type: packets.BYTE})
	}
	for _, slot := range m.Players {
		pack = append(pack, packets.Packet{Data: slot.Team, Type: packets.BYTE})
	}
	for _, slot := range m.Players {
		if slot.User != nil {
			pack = append(pack, packets.Packet{Data: uint32(slot.User.ID), Type: packets.UINT32})
		}
	}
	pack = append(pack,
		packets.Packet{Data: m.HostID, Type: packets.SINT32},
		packets.Packet{Data: m.Settings.GameMode, Type: packets.BYTE},
		packets.Packet{Data: m.Settings.ScoringType, Type: packets.BYTE},
		packets.Packet{Data: m.Settings.TeamType, Type: packets.BYTE},
		packets.Packet{Data: m.Settings.ModMode, Type: packets.BYTE},
	)
	if m.Settings.ModMode == 1 {
		for _, slot := range m.Players {
			pack = append(pack, packets.Packet{Data: uint32(slot.Mods), Type: packets.UINT32})
		}
	}
	pack = append(pack, packets.Packet{Data: 0, Type: packets.UINT32})

	return packets.MakePacket(packetID, pack)
}
