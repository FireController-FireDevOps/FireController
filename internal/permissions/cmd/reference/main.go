package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/FireController-FireDevOps/FireController/internal/permissions"
)

func main() {
	output := flag.String("output", "", "write the generated reference to this path")
	levels := flag.Bool("levels", false, "emit tab-separated levels for an audit")
	flag.Parse()

	generated := permissions.Reference()
	if *levels {
		generated = permissions.Levels()
	}
	var err error
	if *output == "" {
		_, err = fmt.Print(generated)
	} else {
		err = os.WriteFile(*output, []byte(generated), 0644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
