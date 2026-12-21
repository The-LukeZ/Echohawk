package main

import "strings"

const (
	maxCached = 50   // max messages stored per user
	cacheTTL  = 3600 // key expires after 1 hour of inactivity
)

// cachedMsg holds a stored message's location and normalized content,
// parsed back out of the Valkey list entry.
type cachedMsg struct {
	channelID string
	messageID string
	content   string
}

// formatEntry encodes channelID, messageID and content into a single string for Valkey storage.
func formatEntry(channelID, messageID, content string) string {
	return channelID + "|" + messageID + "|" + content
}

// parseEntry decodes a stored Valkey entry. Entries without embedded IDs (legacy/test data)
// return empty strings for channelID and messageID.
func parseEntry(entry string) cachedMsg {
	parts := strings.SplitN(entry, "|", 3)
	if len(parts) == 3 {
		return cachedMsg{channelID: parts[0], messageID: parts[1], content: parts[2]}
	}
	return cachedMsg{content: entry} // legacy format fallback
}

// findEntry returns the raw Valkey entry whose messageID matches. An empty
// messageID never matches, so legacy entries (no IDs) can't be "found" by
// accident. The second return value is Go's comma-ok idiom, like a
// `T | undefined` return in TS but without overloading the value itself.
func findEntry(prev []string, messageID string) (string, bool) {
	if messageID == "" {
		return "", false
	}
	for _, raw := range prev {
		if parseEntry(raw).messageID == messageID {
			return raw, true
		}
	}
	return "", false
}

// findSimilar returns the cached messages whose content is at least `min`
// similar to content. skipMessageID (if non-empty) excludes that message, so
// an edited message is never compared with its own cached copy.
func findSimilar(content string, prev []string, skipMessageID string, min float64) []cachedMsg {
	var out []cachedMsg
	for _, raw := range prev {
		cached := parseEntry(raw)
		if skipMessageID != "" && cached.messageID == skipMessageID {
			continue
		}
		if similarity(content, cached.content) >= min {
			out = append(out, cached)
		}
	}
	return out
}

// updateAction says what a message edit should do to the cache.
// Go has no enums; a named int type plus iota constants is the usual stand-in
// (like a TS `enum` with numeric values).
type updateAction int

const (
	updateSkip    updateAction = iota // not cached, or text unchanged
	updateRemove                      // new text is empty: drop the entry
	updateReplace                     // new text differs: swap the entry
)

// planUpdate decides how an edit to messageID (now newContent, already
// normalized) affects the cached list. oldRaw is the entry to remove or replace.
func planUpdate(prev []string, messageID, newContent string) (string, updateAction) {
	oldRaw, ok := findEntry(prev, messageID)
	if !ok || parseEntry(oldRaw).content == newContent {
		return oldRaw, updateSkip
	}
	if newContent == "" {
		return oldRaw, updateRemove
	}
	return oldRaw, updateReplace
}
