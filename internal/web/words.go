package web

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Coop25/eve-mcp/internal/security"
)

// deeds are the audit log's names for calls and actions in people's words.
var deeds = map[string]string{
	"list_characters": "Listed the characters",
	"get_skills":      "Read a character's skills",
	"get_skill_queue": "Read a skill queue",
	"can_fly":         "Checked who can fly or use something",
	"daily_brief":     "Asked for the daily brief",

	"set_waypoint":             "Set a waypoint",
	"open_in_game":             "Opened a window in the game",
	"save_fitting":             "Saved a fitting",
	"request_fitting_deletion": "Asked to delete a fitting",
	"request_mail":             "Asked to send a mail",
	"request_mail_changes":     "Asked to sort mail",
	"request_contact_changes":  "Asked to change contacts",
	"request_event_answer":     "Asked to answer an event",
	"request_fleet_change":     "Asked to change the fleet",
	"check_actions":            "Checked on its actions",

	"(initialize)": "Connected",
	"(tools/list)": "Asked what it can do",
	"(ping)":       "Checked the connection",

	"(panel_login)":          "Signed in",
	"(character_added)":      "Added or authorized a character",
	"(character_removed)":    "Removed a character",
	"(character_options)":    "Changed what is on for a character",
	"(action_approved)":      "Approved an action in the game",
	"(action_rejected)":      "Rejected an action in the game",
	"(mcp_connected)":        "Connected an MCP client",
	"(mcp_disconnected)":     "Disconnected a person's MCP clients",
	"(mcp_disconnected_all)": "Disconnected everyone's MCP clients",
	"(user_added)":           "Added a person",
	"(user_edited)":          "Edited a person",
	"(user_suspended)":       "Suspended a person",
	"(user_restored)":        "Restored a person",
	"(user_removed)":         "Removed a person",
	"(cut_off)":              "Cut off everyone",
	"(let_back_in)":          "Let everyone back in",
	"(ip_unbanned)":          "Lifted a ban",
	"(local_door_opened)":    "Local door opened",
}

func deed(tool string) string {
	if d := deeds[tool]; d != "" {
		return d
	}
	if tool == "" {
		return "Request"
	}
	return security.Sanitize(strings.Trim(tool, "()"))
}

var outcomes = map[string]verdict{
	"ok":                  {"good", "OK"},
	"requested":           {"good", "Requested"},
	"tool_error":          {"warn", "Answered with an error"},
	"error":               {"warn", "Failed"},
	"timeout":             {"warn", "Took too long"},
	"unfinished":          {"warn", "Not finished"},
	"rejected":            {"warn", "Not understood"},
	"denied_token":        {"bad", "Refused: made-up login"},
	"denied_stopped":      {"bad", "Refused: access was stopped"},
	"denied_local":        {"bad", "Refused: only the admin may use the local door"},
	"denied_discord":      {"bad", "Refused: unknown Discord account"},
	"denied_discord_code": {"bad", "Refused: Discord did not accept the sign-in"},
	"banned_country":      {"bad", "Banned: outside the US"},
}

func outcome(o string) verdict {
	if v, ok := outcomes[o]; ok {
		return v
	}
	if strings.HasPrefix(o, "http_") {
		return verdict{"warn", "Not understood"}
	}
	return verdict{"warn", security.Sanitize(o)}
}

// asked is a call's arguments, one per line. What is not a JSON object stays
// as it is.
func asked(args string) string {
	var m map[string]any
	if json.Unmarshal([]byte(args), &m) != nil {
		return args
	}
	var lines []string
	for k, v := range m {
		if l, ok := v.([]any); ok {
			var all []string
			for _, x := range l {
				all = append(all, plain(x))
			}
			v = strings.Join(all, ", ")
		}
		lines = append(lines, strings.ReplaceAll(k, "_", " ")+": "+plain(v))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func plain(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case map[string]any, []any:
		b, _ := json.Marshal(v)
		return string(b)
	case float64:
		b, _ := json.Marshal(v) // no exponent for IDs
		return string(b)
	}
	return fmt.Sprint(v)
}

// banReason is why an address was banned.
func banReason(why string) string {
	if strings.HasPrefix(why, "country ") {
		return "Outside the US"
	}
	return security.Sanitize(why)
}
