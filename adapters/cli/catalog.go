package cli

import (
	"agentfleet/adapters"
	"agentfleet/proto"
)

func init() { adapters.AddCatalog(Catalog()...) }

// Catalog is the built-in list of one-shot CLI agents. Checked against
// Aider 0.86.2 on 2026-12-22:
//   - --yes-always answers its confirmations; --message-file runs one
//     request and exits.
//   - Its history files go to the session's state dir, not the project;
//     follow-ups restore that history (--restore-chat-history).
//   - Outside a git repository it would `git init` and edit .gitignore:
//     --no-git there; --no-gitignore and --no-auto-commits everywhere, so
//     it leaves the repository's setup and history alone like other agents.
//   - Without a model or API key it opens an OpenRouter browser login and
//     waits 5 minutes: that output stops the run as "not logged in".
func Catalog() []adapters.AgentSpec {
	aider := []string{"--yes-always", "--no-pretty", "--no-stream", "--no-check-update", "--no-show-model-warnings",
		"--no-show-release-notes", "--no-auto-commits", "--no-gitignore", "--no-analytics",
		"--input-history-file", "{state_dir}/aider.input.history", "--chat-history-file", "{state_dir}/aider.chat.history.md",
		"--model", "{model}", "--message-file", "{prompt_file}"}
	return []adapters.AgentSpec{
		{Kind: "aider", Name: "Aider", Driver: proto.DriverCLI, Command: "aider", Version: []string{"--version"},
			MaxAutonomy: proto.AutonomyFullAuto,
			CLI: &adapters.CLITemplate{First: aider, Resume: append(append([]string{}, aider...), "--restore-chat-history"),
				PromptVia: "file", NonRepo: []string{"--no-git"},
				LoginRequired: `No LLM model was specified and no API keys were provided`}},
	}
}
