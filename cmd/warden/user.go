package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/nathanctay/warden/internal/auth"
	"github.com/nathanctay/warden/internal/store"
)

func runUser(ctx context.Context, args []string, logger *log.Logger) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: warden user add --username NAME --subject SUBJECT --roles role1,role2")
	}
	switch args[0] {
	case "add":
		return runUserAdd(ctx, args[1:], logger)
	default:
		return fmt.Errorf("unknown user subcommand %q (want add)", args[0])
	}
}

func runUserAdd(ctx context.Context, args []string, logger *log.Logger) error {
	flags := flag.NewFlagSet("warden user add", flag.ContinueOnError)
	flags.SetOutput(logger.Writer())
	username := flags.String("username", "", "login username")
	subject := flags.String("subject", "", "stable identity subject (e.g. jane)")
	rolesCSV := flags.String("roles", "", "comma-separated roles (e.g. applicant,staff)")
	dbPath := flags.String("db", "warden.db", "SQLite database path")
	migrations := flags.String("migrations", "migrations", "SQL migrations directory")
	passwordFile := flags.String("password-file", "", "read password from file (optional; otherwise prompt)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *username == "" || *subject == "" || *rolesCSV == "" {
		return fmt.Errorf("--username, --subject, and --roles are required")
	}
	roles, err := auth.ParseRolesCSV(*rolesCSV)
	if err != nil {
		return err
	}

	password, err := readPassword(*passwordFile)
	if err != nil {
		return err
	}

	st, err := store.Open(*dbPath, *migrations)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() {
		if cerr := st.Close(); cerr != nil {
			logger.Printf("warden: store close result: %v", cerr)
		}
	}()

	svc, err := auth.NewService(auth.Options{
		Repo:   st,
		Argon2: auth.DefaultArgon2Params(),
		Logger: logger,
	})
	if err != nil {
		return err
	}
	user, err := svc.CreateUser(ctx, *username, password, *subject, roles)
	if err != nil {
		return err
	}
	logger.Printf("warden: created user %q subject=%s roles=%s id=%s", user.Username, user.Subject, strings.Join(user.Roles, ","), user.ID)
	return nil
}

func readPassword(passwordFile string) (string, error) {
	if passwordFile != "" {
		b, err := os.ReadFile(passwordFile)
		if err != nil {
			return "", fmt.Errorf("read password file: %w", err)
		}
		pw := strings.TrimRight(string(b), "\r\n")
		if pw == "" {
			return "", fmt.Errorf("password file is empty")
		}
		if len(pw) > auth.MaxPasswordLen {
			return "", fmt.Errorf("password too long")
		}
		return pw, nil
	}

	if !term.IsTerminal(int(syscall.Stdin)) {
		return "", fmt.Errorf("stdin is not a terminal; use --password-file")
	}
	fmt.Fprint(os.Stderr, "Password: ")
	b1, err := term.ReadPassword(int(syscall.Stdin))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	fmt.Fprint(os.Stderr, "Confirm password: ")
	b2, err := term.ReadPassword(int(syscall.Stdin))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	if string(b1) != string(b2) {
		return "", fmt.Errorf("passwords do not match")
	}
	pw := string(b1)
	if pw == "" {
		return "", fmt.Errorf("password required")
	}
	if len(pw) > auth.MaxPasswordLen {
		return "", fmt.Errorf("password too long")
	}
	return pw, nil
}
