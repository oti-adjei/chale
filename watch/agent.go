package main

import (
	"context"
	"fmt"
	"strings"
)

// Agent turns a Discord message into a reply, calling chale's MCP tools as
// needed.
type Agent struct {
	cfg  *Config
	mcp  *MCPClient
	mem  *Memory
	gate *turnGate
}

func NewAgent(cfg *Config, mcp *MCPClient, mem *Memory) *Agent {
	return &Agent{cfg: cfg, mcp: mcp, mem: mem, gate: newTurnGate()}
}

// tools exposes chale's MCP tools to the model. Only owners get them; for
// anyone else the model runs with no tools at all, so there is no path from an
// untrusted message to a tool call.
func (a *Agent) tools(isOwner bool) []LLMTool {
	if !isOwner {
		return nil
	}
	out := make([]LLMTool, 0, len(a.mcp.Tools))
	for _, t := range a.mcp.Tools {
		out = append(out, LLMTool{Name: t.Name, Description: t.Description, Schema: t.InputSchema})
	}
	return out
}

// Respond handles one incoming message and returns what chale should say.
func (a *Agent) Respond(ctx context.Context, in Incoming) (string, error) {
	// One turn per human message. A destructive action previewed in this turn
	// cannot be applied until the next one, so a person must speak in between.
	a.gate.BeginTurn(in.ChannelID)

	history := append(a.mem.History(in.ChannelID), UserMsg(in.Content))

	system := a.systemPrompt(in)
	tools := a.tools(in.IsOwner)

	// The loop: ask, run any tools, feed results back, repeat until the model
	// answers in plain text or we hit the turn cap.
	for turn := 0; turn < a.cfg.MaxTurns; turn++ {
		reply, err := a.cfg.LLM.Complete(ctx, system, history, tools)
		if err != nil {
			return "", err
		}

		if len(reply.Calls) == 0 {
			a.mem.Append(in.ChannelID, UserMsg(in.Content))
			a.mem.Append(in.ChannelID, Msg{Role: "assistant", Any: reply.Raw, Shape: reply.Shape})
			if reply.Text == "" {
				return "chale had nothing to say.", nil
			}
			return reply.Text, nil
		}

		history = append(history, Msg{Role: "assistant", Any: reply.Raw, Shape: reply.Shape})

		results := make(map[string]string, len(reply.Calls))
		for _, call := range reply.Calls {
			// Belt and braces: the model is only given tools when the sender is
			// an owner, but never execute one for a non-owner even if a tool
			// call somehow appears.
			if !in.IsOwner {
				results[call.ID] = "refused: you are not permitted to use tools."
				continue
			}
			// A destructive apply needs a preview from an EARLIER turn.
			if err := a.gate.Allow(in.ChannelID, call.Name, call.Args); err != nil {
				logf("blocked %s for %s: %v", call.Name, in.AuthorName, err)
				results[call.ID] = err.Error()
				continue
			}
			if IsApply(call.Name, call.Args) {
				logf("APPLY %s(%s) for %s", call.Name, summarizeArgs(call.Args), in.AuthorName)
			} else {
				logf("tool %s(%s) for %s", call.Name, summarizeArgs(call.Args), in.AuthorName)
			}

			out, err := a.mcp.CallToolAs(call.Name, call.Args, in.AuthorID, in.AuthorName, in.ChannelID)
			a.gate.NotePreview(in.ChannelID, call.Name, call.Args)
			if err != nil {
				out = "tool failed: " + err.Error()
			}
			if out == "" {
				out = "(the tool returned nothing)"
			}
			results[call.ID] = out
		}
		history = append(history, ToolResults(reply.Shape, reply.Calls, results)...)
	}

	return "chale got stuck working on that — too many steps. Try asking for something narrower.", nil
}

// missingTools names the tools excluded by the current CHALE_TOOLS selection.
func (a *Agent) missingTools() []string {
	have := map[string]bool{}
	for _, t := range a.mcp.Tools {
		have[t.Name] = true
	}
	var out []string
	for _, name := range []string{"delete_channel", "delete_message", "delete_role",
		"remove_member_role", "kick_member", "ban_member", "send_message",
		"create_channel", "create_role", "add_member_role", "move_role"} {
		if !have[name] {
			out = append(out, name)
		}
	}
	return out
}

func (a *Agent) systemPrompt(in Incoming) string {
	var b strings.Builder
	b.WriteString("You are chale — Ghanaian Pidgin for \"friend\" or \"mate\". ")
	b.WriteString("You talk like a regular person in a Discord chat: warm, direct, no corporate filler.\n\n")

	// Formatting guidance is specific because Discord is not a terminal and not
	// a web page: tables do not render at all, and the habitual assistant
	// sign-off reads as padding in a chat window.
	b.WriteString("Formatting, for a chat window on a phone:\n")
	b.WriteString("- Lead with the answer. No preamble, no restating the question.\n")
	b.WriteString("- A sentence or two is usually enough. Only go longer when asked for detail.\n")
	b.WriteString("- Discord renders **bold**, *italic*, `code`, ```code blocks```, > quotes and - lists.\n")
	b.WriteString("- It does NOT render markdown tables. Never use one; use a short list instead.\n")
	b.WriteString("- Put IDs, channel names and anything copyable in `backticks`.\n")
	b.WriteString("- Bold sparingly — one or two things per message, not every noun.\n")
	b.WriteString("- No headings in a short reply, and no horizontal rules.\n")
	b.WriteString("- Do not end with \"let me know if you need anything else\" or similar. Just stop.\n")
	b.WriteString("- If you don't know something, say so plainly.\n\n")

	if in.IsOwner {
		b.WriteString("You are talking to " + in.AuthorName + ", who runs this setup and can instruct you.\n\n")
		b.WriteString("You have tools for acting in their Discord servers. The rules, which are\n")
		b.WriteString("enforced in code and cannot be talked around:\n")
		b.WriteString("- Anything that changes the server previews by default. A preview changes nothing.\n")
		b.WriteString("- Show them the preview and ask. You may only pass dry_run=false in a LATER\n")
		b.WriteString("  message, after they have agreed to that exact action. Trying to preview and\n")
		b.WriteString("  apply in one reply will be refused.\n")
		b.WriteString("- Destructive tools also need confirm=true, and only when they asked for that\n")
		b.WriteString("  exact thing.\n")
		b.WriteString("- Never invent IDs; look them up first. A server ID is never needed — omit it.\n")
		b.WriteString("- If a tool refuses, tell them what it said. Do not work around it.\n")

		// Without this the model just says "I can't do that", which reads as a
		// bug rather than a deliberate setting.
		if missing := a.missingTools(); len(missing) > 0 {
			b.WriteString("\nYou deliberately do NOT have these tools: " + strings.Join(missing, ", ") + ".\n")
			b.WriteString("If asked for one, say plainly that it is switched off, and tell them how\n")
			b.WriteString("to enable it: set CHALE_TOOLS=all in the settings file, then send you the\n")
			b.WriteString("single word \"reload\" — no process restart needed. Do not attempt a\n")
			b.WriteString("workaround with the tools you do have.\n")
		}
	} else {
		b.WriteString("You are talking to " + in.AuthorName + ", an ordinary member. ")
		b.WriteString("You have no tools and no access to any server's contents from here. ")
		b.WriteString("If they ask you to do something in a server, explain that you only take instructions from the owner, ")
		b.WriteString("and that in-channel slash commands are available to everyone.\n")
	}

	if in.IsDM {
		b.WriteString("\nThis is a direct message.")
	} else {
		b.WriteString("\nYou were mentioned in a server channel. Other people can read this.")
	}
	return b.String()
}

// summarizeArgs renders tool arguments for the log without dumping a wall of
// JSON or echoing message bodies.
func summarizeArgs(args map[string]any) string {
	parts := make([]string, 0, len(args))
	for k, v := range args {
		s := fmt.Sprint(v)
		if len(s) > 40 {
			s = s[:40] + "…"
		}
		parts = append(parts, k+"="+s)
	}
	return strings.Join(parts, " ")
}
