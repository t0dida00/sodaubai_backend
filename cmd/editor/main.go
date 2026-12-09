// Command editor manages editor accounts of the admin UI (DATABASE_URL).
//
//	go run ./cmd/editor create -email an@example.com -name "Biên tập viên An"
//	go run ./cmd/editor password -email an@example.com
//
// The password is read from the EDITOR_PASSWORD environment variable, or
// else from the first line of standard input.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"dramadar-backend/internal/auth"
	"dramadar-backend/internal/db"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 || (args[0] != "create" && args[0] != "password") {
		return errors.New("usage: editor create -email E -name N | editor password -email E")
	}
	cmd := args[0]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	email := fs.String("email", "", "editor email (required)")
	name := fs.String("name", "", "display name (create only)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *email == "" {
		return errors.New("-email is required")
	}

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	password, err := readPassword()
	if err != nil {
		return err
	}

	ctx := context.Background()
	pool, err := db.Open(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	svc := auth.NewService(pool, time.Now)

	if cmd == "create" {
		id, err := svc.CreateEditor(ctx, *email, *name, password)
		if err != nil {
			return err
		}
		fmt.Printf("created editor %d (%s)\n", id, auth.NormalizeEmail(*email))
		return nil
	}
	if err := svc.SetPassword(ctx, *email, password); err != nil {
		return err
	}
	fmt.Println("password updated")
	return nil
}

func readPassword() (string, error) {
	if p := os.Getenv("EDITOR_PASSWORD"); p != "" {
		return p, nil
	}
	fmt.Fprint(os.Stderr, "Password: ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", errors.New("no password given (set EDITOR_PASSWORD or pipe it on stdin)")
	}
	return strings.TrimRight(line, "\r\n"), nil
}
