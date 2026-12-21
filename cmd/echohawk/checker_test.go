package main

import (
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
)

// An update with no author (ID 0) must be ignored before anything touches
// Valkey or the client. The Checker here has neither, so reaching that code
// would panic: a clean return is the pass condition.
func TestHandleMessageUpdate_IgnoresMissingAuthor(t *testing.T) {
	guild := snowflake.ID(1)
	c := &Checker{guildID: guild}
	c.SetCfg(&Config{})

	e := &events.GuildMessageUpdate{
		GenericGuildMessage: &events.GenericGuildMessage{
			GenericEvent: events.NewGenericEvent(nil, 0, 0),
			MessageID:    10,
			Message:      discord.Message{ID: 10, Content: "spam"},
			ChannelID:    2,
			GuildID:      guild,
		},
	}
	c.HandleMessageUpdate(e)
}
