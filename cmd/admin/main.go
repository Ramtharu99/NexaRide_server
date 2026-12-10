// Command admin changes a user's role from the command line. Admin access is
// never granted through the public API (PRD §2.3), so the first administrator
// is created here by someone with database access:
//
//	go run ./cmd/admin -email you@example.com -role admin
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"nexaride-backend/config"
	"nexaride-backend/pkg/database"
)

func main() {
	email := flag.String("email", "", "email of an existing, verified account")
	role := flag.String("role", "admin", "new role: admin, provider or customer")
	flag.Parse()

	if *email == "" || (*role != "admin" && *role != "provider" && *role != "customer") {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(strings.ToLower(strings.TrimSpace(*email)), *role); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(email, role string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctx := context.Background()
	db, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	var id string
	var verified bool
	err = db.QueryRow(ctx, `
		UPDATE users SET role = $2, updated_at = now()
		WHERE email = $1 AND deleted_at IS NULL
		RETURNING id, email_verified_at IS NOT NULL`, email, role).Scan(&id, &verified)
	if err != nil {
		return fmt.Errorf("no account found for %s (%w)", email, err)
	}
	fmt.Printf("%s (%s) is now %s\n", email, id, role)
	if !verified {
		fmt.Println("note: this account's email is not verified yet, so it cannot sign in until it is")
	}
	return nil
}
