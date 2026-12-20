package main

import (
	"os"

	"github.com/spf13/cobra"
)

func main() {
	var name string
	root := &cobra.Command{Use: "hello", Run: func(cmd *cobra.Command, args []string) { cmd.Println("hello,", name) }}
	root.Flags().StringVar(&name, "name", "world", "who")
	root.SetArgs(os.Args[1:])
	if err := root.Execute(); err != nil {
		os.Exit(1)
	}
}
