package main

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	valkey "github.com/valkey-io/valkey-go"
)

// Checker holds shared state - the Valkey client and the runtime config
// loaded from SQLite. Structs replace classes in Go: no constructor, just
// initialize the fields.
//
// cfg is an atomic.Pointer rather than a plain *Config so that /config
// commands can swap in a freshly-loaded Config without a bot restart, and
// without readers on the hot message path blocking on a lock.
type Checker struct {
	vk      valkey.Client
	guildID snowflake.ID
	store   *configStore
	cfg     atomic.Pointer[Config]
}

// Cfg returns the currently active Config. Safe to call concurrently with
// SetCfg.
func (c *Checker) Cfg() *Config {
	return c.cfg.Load()
}

// SetCfg swaps in a new Config, e.g. after a /config command mutates SQLite.
func (c *Checker) SetCfg(cfg *Config) {
	c.cfg.Store(cfg)
}

// isChannelExcluded checks channelID and walks up its parent chain (thread -> parent
// channel -> category) against excludedChannels, so excluding a channel or category also
// excludes its threads/children. Parent lookups use disgo's in-memory channel cache
// (populated from gateway events), so no extra REST calls or Valkey round-trips are needed.
// Channels only nest two levels deep on Discord (category -> channel -> thread), so the
// loop bound is just a safety net against unexpected data, not an expected case.
func (c *Checker) isChannelExcluded(caches cache.Caches, channelID snowflake.ID, excluded map[snowflake.ID]bool) bool {
	id := channelID
	for range 5 {
		if excluded[id] {
			return true
		}
		ch, ok := caches.Channel(id)
		if !ok {
			return false
		}
		parentID := ch.ParentID()
		if parentID == nil {
			return false
		}
		id = *parentID
	}
	return false
}

// HandleMessage is the core logic, called for every non-bot message.
// The method receiver (c *Checker) is Go's way of attaching functions to a struct -
// like a class method, but declared separately. c is equivalent to `this` in TS.
func (c *Checker) HandleMessage(e *events.MessageCreate) {
	ctx := context.Background()
	msg := e.Message
	cfg := c.Cfg()

	if msg.Author.Bot {
		return
	}

	if c.isChannelExcluded(e.Client().Caches, msg.ChannelID, cfg.ExcludedChannels) {
		return
	}

	if msg.GuildID == nil || *msg.GuildID != c.guildID {
		return // ignore DMs and messages from other servers
	}

	content := normalize(msg.Content, cfg.UnifyAttachments)
	if content == "" {
		return // skip embeds-only or empty messages
	}

	println("Received message:", content)

	userID := msg.Author.ID.String()
	msgKey := fmt.Sprintf("user:%s:messages", userID)

	// --- Step 1: Fetch the user's last N messages from Valkey ---
	// .Do() sends a single command. The builder pattern (B().Lrange()...) is
	// valkey-go's typed command builder - no raw string commands.
	prev, err := c.vk.Do(ctx,
		c.vk.B().Lrange().Key(msgKey).Start(0).Stop(-1).Build(),
	).AsStrSlice()

	// IsValkeyNil means the key doesn't exist yet - not a real error.
	if err != nil && !valkey.IsValkeyNil(err) {
		fmt.Println("valkey fetch error:", err)
		return
	}

	// --- Step 2: Find similar previous messages and collect their IDs for potential deletion ---
	similarMsgs := findSimilar(content, prev, "", cfg.SimilarityMin)

	// --- Step 3: Store the new message with its channel/message IDs ---
	// Format: channelID|messageID|content - lets delete_all recover the IDs later.
	// LPUSH → prepend, LTRIM → keep only last 30, EXPIRE → reset the 1h TTL.
	entry := formatEntry(msg.ChannelID.String(), msg.ID.String(), content)
	c.vk.DoMulti(ctx,
		c.vk.B().Lpush().Key(msgKey).Element(entry).Build(),
		c.vk.B().Ltrim().Key(msgKey).Start(0).Stop(int64(maxCached-1)).Build(),
		c.vk.B().Expire().Key(msgKey).Seconds(cacheTTL).Build(),
	)

	if len(similarMsgs) == 0 {
		return
	}

	c.recordMatch(ctx, e.Client(), msg, cfg, content, similarMsgs)
}

// markCounted records that messageID has already counted toward the user's
// similarity counter. SADD returns 1 only the first time a member is added
// to the set, so the bool tells the caller whether this is the first count
// for that message. The set shares the message cache's TTL.
func (c *Checker) markCounted(ctx context.Context, userID, messageID string) (bool, error) {
	countedKey := fmt.Sprintf("user:%s:counted", userID)
	// SADD and EXPIRE go out together as one MULTI/EXEC transaction, so the
	// set can't end up without a TTL if the second command were to fail
	// on its own. DoMulti returns one result per command, in order.
	res := c.vk.DoMulti(ctx,
		c.vk.B().Multi().Build(),
		c.vk.B().Sadd().Key(countedKey).Member(messageID).Build(),
		c.vk.B().Expire().Key(countedKey).Seconds(cacheTTL).Build(),
		c.vk.B().Exec().Build(),
	)
	execRes, err := res[3].ToArray()
	if err != nil {
		return false, err
	}
	added, err := execRes[0].AsInt64()
	if err != nil {
		return false, err
	}
	if err := execRes[1].Error(); err != nil {
		return false, err
	}
	return added == 1, nil
}

// recordMatch is the counting step shared by new messages and edits: it
// counts msg at most once, bumps the rolling counter and fires the actions
// when the threshold is reached.
func (c *Checker) recordMatch(ctx context.Context, client *bot.Client, msg discord.Message, cfg *Config, content string, similarMsgs []cachedMsg) {
	first, err := c.markCounted(ctx, msg.Author.ID.String(), msg.ID.String())
	if err != nil {
		fmt.Println("valkey sadd error:", err)
		return
	}
	if !first {
		return // this message already counted once (e.g. an earlier edit)
	}

	counterKey := fmt.Sprintf("user:%s:similar_count", msg.Author.ID.String())

	// --- Step 4: Increment the rolling similarity counter ---
	// INCR is atomic, so concurrent messages won't cause a race condition.
	count, err := c.vk.Do(ctx,
		c.vk.B().Incr().Key(counterKey).Build(),
	).AsInt64()
	if err != nil {
		fmt.Println("valkey incr error:", err)
		return
	}

	// Set the TTL only on first increment (count == 1 means key was just created).
	// This starts the window from the first similar message.
	if count == 1 {
		c.vk.Do(ctx, c.vk.B().Expire().Key(counterKey).Seconds(cfg.WindowSeconds).Build())
	}

	// --- Step 5: Execute configured actions when threshold exceeded, then reset counter ---
	if count >= cfg.AlertAfter {
		c.vk.Do(ctx, c.vk.B().Del().Key(counterKey).Build())
		c.executeActions(client, msg, cfg, count, content, similarMsgs)
	}
}

// replaceEntry swaps oldRaw for newRaw in the list at key, keeping its
// position. LINSERT and LREM both find the entry by its exact text rather
// than by index, so a message pushed onto the list in between can't make
// them hit the wrong entry. Returns false when oldRaw is no longer in the
// list (e.g. it was trimmed away), in which case nothing changes.
func (c *Checker) replaceEntry(ctx context.Context, key, oldRaw, newRaw string) (bool, error) {
	pos, err := c.vk.Do(ctx,
		c.vk.B().Linsert().Key(key).Before().Pivot(oldRaw).Element(newRaw).Build(),
	).AsInt64()
	if err != nil {
		return false, err
	}
	if pos == -1 {
		return false, nil // pivot not found
	}
	if err := c.vk.Do(ctx, c.vk.B().Lrem().Key(key).Count(1).Element(oldRaw).Build()).Error(); err != nil {
		return false, err
	}
	return true, nil
}

// HandleMessageUpdate runs when a guild message is edited. It refreshes the
// cached copy of the message (if we have one) and runs the edited text
// through the same similarity check as a new message, so a user can't send
// unique messages and then edit them into duplicates to avoid detection.
func (c *Checker) HandleMessageUpdate(e *events.GuildMessageUpdate) {
	ctx := context.Background()
	msg := e.Message
	cfg := c.Cfg()

	if msg.Author.Bot {
		return
	}
	// Discord sends full message objects on updates, so this shouldn't
	// happen; it guards against a partial payload being read as user 0.
	if msg.Author.ID == 0 {
		return
	}
	if e.GuildID != c.guildID {
		return
	}
	if c.isChannelExcluded(e.Client().Caches, e.ChannelID, cfg.ExcludedChannels) {
		return
	}

	content := normalize(msg.Content, cfg.UnifyAttachments)
	msgKey := fmt.Sprintf("user:%s:messages", msg.Author.ID.String())

	prev, err := c.vk.Do(ctx,
		c.vk.B().Lrange().Key(msgKey).Start(0).Stop(-1).Build(),
	).AsStrSlice()
	if err != nil && !valkey.IsValkeyNil(err) {
		fmt.Println("valkey fetch error:", err)
		return
	}

	// e.OldMessage is not used: disgo only fills it from its message cache,
	// which this bot doesn't enable, so our own Valkey entry is the old copy.
	oldRaw, action := planUpdate(prev, msg.ID.String(), content)
	switch action {
	case updateSkip:
		return // not cached, or the text didn't change (e.g. a link preview loaded)
	case updateRemove:
		c.vk.Do(ctx, c.vk.B().Lrem().Key(msgKey).Count(1).Element(oldRaw).Build())
		return
	}

	newRaw := formatEntry(e.ChannelID.String(), msg.ID.String(), content)
	similar, ok, err := c.applyEdit(ctx, msgKey, oldRaw, newRaw, msg.ID.String(), content, cfg.SimilarityMin)
	if err != nil {
		fmt.Println("valkey replace error:", err)
		return
	}
	if !ok {
		return // entry was trimmed or expired between LRANGE and LINSERT
	}
	if len(similar) == 0 {
		return
	}
	c.recordMatch(ctx, e.Client(), msg, cfg, content, similar)
}

// applyEdit swaps the edited message's entry in place, then re-reads the
// list and compares the new text against the user's other messages. The
// re-read (instead of reusing the list read before the swap) means two
// edits by the same user at the same moment still see each other's new
// text: whichever re-reads last sees both. ok is false when the old entry
// was already gone, in which case nothing is compared.
func (c *Checker) applyEdit(ctx context.Context, key, oldRaw, newRaw, messageID, content string, min float64) (similar []cachedMsg, ok bool, err error) {
	replaced, err := c.replaceEntry(ctx, key, oldRaw, newRaw)
	if err != nil || !replaced {
		return nil, false, err
	}
	fresh, err := c.vk.Do(ctx, c.vk.B().Lrange().Key(key).Start(0).Stop(-1).Build()).AsStrSlice()
	if err != nil && !valkey.IsValkeyNil(err) {
		return nil, false, err
	}
	return findSimilar(content, fresh, messageID, min), true, nil
}
