// Command loadgen is the load tool for Mercury's horizontal-scaling benchmark.
//
//	loadgen mock  -addr 127.0.0.1:19850      # OpenAI-compatible mock model on its own
//	loadgen bench -mercury ./mercury -config C ...   # start Mercury processes, set up, load, report
//
// See README.md next to this file.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "mock":
		mockMain(os.Args[2:])
	case "bench":
		benchMain(os.Args[2:])
	case "kb":
		kbMain(os.Args[2:])
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: loadgen mock [flags] | loadgen bench [flags] | loadgen kb build|search|update [flags]   (-h after the command lists flags)")
	os.Exit(2)
}
