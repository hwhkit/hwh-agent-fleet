// Package clitest is a fake one-shot CLI agent for tests:
//
//	--version          print "fake-cli 2.3.4"
//	--msg TEXT         prompt as an argument
//	--file PATH        prompt in a file
//	--stdin            prompt on stdin
//	--resumed          prefix the reply with "resumed "
//
//	--where DIR        reply with the argument (tests placeholders)
//	--no-git           reply with "no-git"
//
// Prompt keywords: "sleep" waits 10s, "fail" exits 3 with "boom" on stderr,
// "nologin" prints a login prompt and waits 30s (like Aider without a key).
package clitest

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// Main runs the fake with args (without the program name).
func Main(args []string) int {
	prompt, prefix := "", ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--version":
			fmt.Println("fake-cli 2.3.4")
			return 0
		case "--msg":
			i++
			prompt = args[i]
		case "--file":
			i++
			b, _ := os.ReadFile(args[i])
			prompt = string(b)
		case "--stdin":
			b, _ := io.ReadAll(os.Stdin)
			prompt = string(b)
		case "--resumed":
			prefix = "resumed "
		case "--where":
			i++
			prefix += "where=" + args[i] + " "
		case "--no-git":
			prefix += "no-git "
		}
	}
	switch {
	case strings.Contains(prompt, "nologin"):
		fmt.Println("No LLM model was specified and no API keys were provided.")
		fmt.Println("Waiting up to 5 minutes for you to finish in the browser...")
		time.Sleep(30 * time.Second)
		return 1
	case strings.Contains(prompt, "sleep"):
		time.Sleep(10 * time.Second)
	case strings.Contains(prompt, "fail"):
		fmt.Fprintln(os.Stderr, "boom")
		return 3
	}
	fmt.Printf("\x1b[32m%secho:\x1b[0m %s\n", prefix, prompt)
	return 0
}
