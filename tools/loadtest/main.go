// Command loadtest drives the open-loop load and fault-injection runs of
// .github/workflows/load.yml against `aiplex dev`:
//
//	loadtest upstream -listen 127.0.0.1:19090    serve the shared OpenAI and MCP fakes
//	loadtest seed -origin http://127.0.0.1:18474  add access point "load" (model load-gpt, tools load-tools)
//	loadtest targets -dir DIR                     write vegeta targets for a model call and a tool call
//	loadtest check -thresholds FILE NAME=REPORT   compare vegeta JSON reports with thresholds
//	loadtest faults -thresholds FILE              apply toxiproxy profiles and assert errors and usage
//
// AIPLEX_URL and AIPLEX_TOKEN (from `aiplex dev env`) select the API. The
// upstream sits behind toxiproxy so faults are injected on the wire between
// the API and the provider, not inside either.
//
// Another command needs neither of them. It measures what the quota store of a
// PostgreSQL database adds to a call when all calls draw from one tenant budget:
//
//	AIPLEX_LOADTEST_DATABASE_URL=postgres://… loadtest quota -rate 33 -duration 10s
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: loadtest upstream|seed|targets|check|faults|quota [flags]")
		os.Exit(2)
	}
	var err error
	args := os.Args[2:]
	switch os.Args[1] {
	case "upstream":
		err = serveUpstream(args)
	case "seed":
		err = seed(args)
	case "targets":
		err = targets(args)
	case "check":
		err = check(args, os.Stdout)
	case "faults":
		err = faults(args, os.Stdout)
	case "quota":
		err = quota(args, os.Stdout)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadtest:", err)
		os.Exit(1)
	}
}
