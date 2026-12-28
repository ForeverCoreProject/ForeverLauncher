// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: GPL-2.0-or-later

package addonindex

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/community"
	"github.com/ForeverCoreProject/ForeverLauncher/web/internal/pyjson"
)

// categoryTopics is each category of the Addons tab and the GitHub topics that put an addon in it: WowUp Hub's
// category names (package wowup), so an addon from the index sits under the same category as one from the hub.
var categoryTopics = map[string][]string{
	"Achievements":         {"achievements", "achievement"},
	"Action Bars":          {"action-bars", "actionbars", "action-bar"},
	"Auction & Economy":    {"auction-house", "auction", "economy", "gold", "trading"},
	"Bags & Inventory":     {"bags", "bag", "inventory", "bank"},
	"Boss Encounters":      {"boss-mods", "bossmods", "raid", "raiding", "dungeon", "dungeons", "encounters"},
	"Buffs & Debuffs":      {"buffs", "debuffs", "auras", "weakauras"},
	"Chat & Communication": {"chat", "communication"},
	"Class":                {"class", "classes", "rotation"},
	"Combat": {
		"combat", "damage-meter", "dps", "dps-meter", "healing", "nameplates", "threat", "combat-log",
	},
	"Companions":        {"pets", "mounts", "companions", "battle-pets"},
	"Data Export":       {"data-export", "export"},
	"Development Tools": {"development", "developer-tools", "debug", "debugging"},
	"Guild":             {"guild"},
	"Libraries":         {"library", "libraries", "lib"},
	"Mail":              {"mail", "mailbox"},
	"Map & Minimap":     {"map", "maps", "minimap", "navigation", "worldmap", "pathfinding"},
	"Professions":       {"professions", "profession", "crafting", "fishing", "gathering"},
	"PvP":               {"pvp", "arena", "battlegrounds"},
	"Quests & Leveling": {"quests", "quest", "questing", "leveling", "guide", "guides"},
	"Roleplay":          {"roleplay", "rp"},
	"Tooltips":          {"tooltip", "tooltips"},
	"Unit Frames":       {"unit-frames", "unitframes", "unit-frame", "raid-frames", "party-frames"},
}

// topicCategory is categoryTopics turned around: a topic's category.
var topicCategory = func() map[string]string {
	out := map[string]string{}
	for category, topics := range categoryTopics {
		for _, t := range topics {
			out[t] = category
		}
	}
	return out
}()

// Categories is the Addons tab's categories for a repository's GitHub topics, each once, in the topics' order.
func Categories(topics []string) []any {
	out := []any{}
	for _, t := range topics {
		if c, ok := topicCategory[strings.ToLower(t)]; ok && !slices.Contains(out, any(c)) {
			out = append(out, c)
		}
	}
	return out
}

// topicsOf is a search result's or a repository's topics.
func topicsOf(repo any) []string {
	var out []string
	for _, t := range pyjson.As[[]any](pyjson.Get(repo, "topics")) {
		if s, ok := t.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// categorize gives a discovered entry its categories from its repository's topics: the repository search's when it
// was found that way, else the repository's own (one request, for code search's finds that became entries).
func categorize(ctx context.Context, g *community.GitHub, entry *pyjson.Object, known map[string][]string) {
	repo := pyjson.Str(pyjson.Get(entry, "repo"))
	topics, ok := known[strings.ToLower(repo)]
	if !ok {
		status, info, err := g.GetJSON(ctx, community.API+"/repos/"+repo)
		if err != nil || status != http.StatusOK {
			return
		}
		topics = topicsOf(info)
	}
	entry.Set("tags", Categories(topics))
}
