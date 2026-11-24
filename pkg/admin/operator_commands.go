package admin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mmokit/mmokit/pkg/cmdsys"
	"github.com/mmokit/mmokit/pkg/logger"
	"github.com/mmokit/mmokit/pkg/persist"
	"github.com/mmokit/mmokit/pkg/services/auth"
)

// ── admin.operator.create ────────────────────────────────────────────────────

type adminOperatorCreateArgs struct {
	Username string   `cmd:"help=operator username (lowercased)"`
	Password string   `cmd:"secret,help=initial password"`
	Grants   []string `cmd:"optional,help=grant patterns; default *.*"`
}

type adminOperatorCreateResult struct {
	Username string   `json:"username"`
	Grants   []string `json:"grants"`
}

// ── admin.operator.delete ────────────────────────────────────────────────────

type adminOperatorDeleteArgs struct {
	Username string `cmd:"help=operator username"`
}

type adminOperatorDeleteResult struct {
	Username string `json:"username"`
}

// ── admin.operator.password ──────────────────────────────────────────────────

type adminOperatorPasswordArgs struct {
	Username string `cmd:"help=operator username"`
	Password string `cmd:"secret,help=new password"`
}

type adminOperatorPasswordResult struct {
	Username string `json:"username"`
}

// ── admin.self.password ──────────────────────────────────────────────────────

// selfPasswordVerb lets an operator change their own password. It is the only
// verb a must-change-password session may call (passwordChangeRoute), and
// every admin HTTP caller holds its capability (selfPasswordGrant).
const (
	selfPasswordVerb       = "admin.self.password"
	selfPasswordCapability = cmdsys.Capability("admin.self.password")
)

// minOperatorPasswordLen is the shortest password admin.self.password
// accepts. Admin operators hold cluster-wide grants behind a single factor,
// so it is stricter than the player service's 8.
const minOperatorPasswordLen = 12

type adminSelfPasswordArgs struct {
	Current string `cmd:"secret,help=your current password"`
	New     string `cmd:"secret,help=your new password (at least 12 characters, different from the current one)"`
}

type adminSelfPasswordResult struct {
	Username string `json:"username"`
}

// ── admin.operator.list ──────────────────────────────────────────────────────

type adminOperatorListArgs struct{}

type adminOperatorListResult struct {
	Operators []adminOperatorListRow `json:"operators"`
}

type adminOperatorListRow struct {
	Username  string   `json:"username"`
	Grants    []string `json:"grants"`
	CreatedAt string   `json:"createdAt"`
	UpdatedAt string   `json:"updatedAt"`
}

// operatorDeps is what the operator verbs act on: the operator table, the
// admin session store whose sessions a delete or password change revokes,
// and the logger operator-account events go to (admin category; nil drops
// them).
type operatorDeps struct {
	repo     persist.AdminOperatorRepository
	sessions SessionStore
	log      *logger.Logger
}

// RegisterOperatorCommands installs the admin.operator.* verbs and
// admin.self.password against reg. The four admin.operator.* verbs share the
// admin.operator capability (the first-run operator's *.* grant subsumes it);
// admin.self.password has its own, which every admin session holds. Deleting
// an operator or changing a password revokes that operator's sessions in
// sessions; log receives operator-account events under the admin category.
func RegisterOperatorCommands(reg *cmdsys.Registry, repo persist.AdminOperatorRepository, sessions SessionStore, log *logger.Logger) error {
	if reg == nil {
		return fmt.Errorf("admin: RegisterOperatorCommands: nil registry")
	}
	if repo == nil {
		return fmt.Errorf("admin: RegisterOperatorCommands: nil operator repo")
	}
	if sessions == nil {
		return fmt.Errorf("admin: RegisterOperatorCommands: nil session store")
	}
	d := operatorDeps{repo: repo, sessions: sessions, log: log}

	if err := reg.Register(cmdsys.Command{
		Verb:        "admin.operator.create",
		Capability:  "admin.operator",
		Description: "create a new admin dashboard operator",
		Route:       cmdsys.RouteLocal,
		Args:        adminOperatorCreateArgs{},
		Result:      &adminOperatorCreateResult{},
		Handler:     makeAdminOperatorCreate(d),
	}); err != nil {
		return fmt.Errorf("admin.operator.create: %w", err)
	}

	if err := reg.Register(cmdsys.Command{
		Verb:        "admin.operator.delete",
		Capability:  "admin.operator",
		Description: "delete an admin dashboard operator",
		Route:       cmdsys.RouteLocal,
		Args:        adminOperatorDeleteArgs{},
		Result:      &adminOperatorDeleteResult{},
		Handler:     makeAdminOperatorDelete(d),
	}); err != nil {
		return fmt.Errorf("admin.operator.delete: %w", err)
	}

	if err := reg.Register(cmdsys.Command{
		Verb:        "admin.operator.password",
		Capability:  "admin.operator",
		Description: "rotate an admin dashboard operator's password",
		Route:       cmdsys.RouteLocal,
		Args:        adminOperatorPasswordArgs{},
		Result:      &adminOperatorPasswordResult{},
		Handler:     makeAdminOperatorPassword(d),
	}); err != nil {
		return fmt.Errorf("admin.operator.password: %w", err)
	}

	if err := reg.Register(cmdsys.Command{
		Verb:        selfPasswordVerb,
		Capability:  selfPasswordCapability,
		Description: "change your own admin dashboard password (requires the current one)",
		Route:       cmdsys.RouteLocal,
		Args:        adminSelfPasswordArgs{},
		Result:      &adminSelfPasswordResult{},
		Handler:     makeAdminSelfPassword(d),
	}); err != nil {
		return fmt.Errorf("%s: %w", selfPasswordVerb, err)
	}

	if err := reg.Register(cmdsys.Command{
		Verb:        "admin.operator.list",
		Capability:  "admin.operator",
		Description: "list every admin dashboard operator",
		Route:       cmdsys.RouteLocal,
		Args:        adminOperatorListArgs{},
		Result:      &adminOperatorListResult{},
		Handler:     makeAdminOperatorList(d),
	}); err != nil {
		return fmt.Errorf("admin.operator.list: %w", err)
	}

	return nil
}

func makeAdminOperatorCreate(d operatorDeps) cmdsys.HandlerFunc {
	return func(ctx context.Context, env *cmdsys.Env, raw any) (any, error) {
		args, ok := raw.(adminOperatorCreateArgs)
		if !ok {
			return nil, fmt.Errorf("admin.operator.create: bad args type %T", raw)
		}
		username := strings.ToLower(strings.TrimSpace(args.Username))
		if username == "" {
			return nil, fmt.Errorf("admin.operator.create: username required")
		}
		if args.Password == "" {
			return nil, fmt.Errorf("admin.operator.create: password required")
		}
		grants := args.Grants
		if len(grants) == 0 {
			grants = []string{"*.*"}
		} else {
			grants = slices.Clone(grants)
		}
		hash, err := hashOperatorPassword(d.log, "admin.operator.create", args.Password)
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		op := &persist.AdminOperator{
			Username:     username,
			PasswordHash: hash,
			Grants:       grants,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := d.repo.Create(ctx, op); err != nil {
			return nil, fmt.Errorf("admin.operator.create: %w", err)
		}
		return &adminOperatorCreateResult{Username: username, Grants: grants}, nil
	}
}

func makeAdminOperatorDelete(d operatorDeps) cmdsys.HandlerFunc {
	return func(ctx context.Context, env *cmdsys.Env, raw any) (any, error) {
		args, ok := raw.(adminOperatorDeleteArgs)
		if !ok {
			return nil, fmt.Errorf("admin.operator.delete: bad args type %T", raw)
		}
		username := strings.ToLower(strings.TrimSpace(args.Username))
		if username == "" {
			return nil, fmt.Errorf("admin.operator.delete: username required")
		}
		// Self-delete guard: prevents an operator from locking themselves
		// out by name. The console caller-ID is "console", which collides
		// only if an operator named "console" exists (acceptable degenerate
		// case).
		if env != nil && strings.ToLower(env.Caller.ID) == username {
			return nil, fmt.Errorf("admin.operator.delete: cannot delete yourself")
		}
		// Confirm the target exists first so the unknown-user case doesn't
		// get misclassified as "last operator" by the count guard below.
		if _, err := d.repo.GetByUsername(ctx, username); err != nil {
			if errors.Is(err, persist.ErrNotFound) {
				return nil, err
			}
			return nil, fmt.Errorf("admin.operator.delete: lookup: %w", err)
		}
		n, err := d.repo.Count(ctx)
		if err != nil {
			return nil, fmt.Errorf("admin.operator.delete: count: %w", err)
		}
		if n <= 1 {
			return nil, fmt.Errorf("admin.operator.delete: cannot delete the last admin operator")
		}
		if err := d.repo.Delete(ctx, username); err != nil {
			return nil, fmt.Errorf("admin.operator.delete: %w", err)
		}
		if err := revokeOperatorSessions(d, "admin.operator.delete", username); err != nil {
			return nil, err
		}
		return &adminOperatorDeleteResult{Username: username}, nil
	}
}

func makeAdminOperatorPassword(d operatorDeps) cmdsys.HandlerFunc {
	return func(ctx context.Context, env *cmdsys.Env, raw any) (any, error) {
		args, ok := raw.(adminOperatorPasswordArgs)
		if !ok {
			return nil, fmt.Errorf("admin.operator.password: bad args type %T", raw)
		}
		username := strings.ToLower(strings.TrimSpace(args.Username))
		if username == "" {
			return nil, fmt.Errorf("admin.operator.password: username required")
		}
		if args.Password == "" {
			return nil, fmt.Errorf("admin.operator.password: password required")
		}
		hash, err := hashOperatorPassword(d.log, "admin.operator.password", args.Password)
		if err != nil {
			return nil, err
		}
		// UpdatePasswordHash returns persist.ErrNotFound for unknown users —
		// surface it directly so callers can errors.Is-match.
		if err := d.repo.UpdatePasswordHash(ctx, username, hash, false); err != nil {
			if errors.Is(err, persist.ErrNotFound) {
				return nil, err
			}
			return nil, fmt.Errorf("admin.operator.password: %w", err)
		}
		if err := revokeOperatorSessions(d, "admin.operator.password", username); err != nil {
			return nil, err
		}
		return &adminOperatorPasswordResult{Username: username}, nil
	}
}

// makeAdminSelfPassword changes the caller's own password. "Self" is the
// operator an admin dashboard session belongs to, so any other source (the
// console's caller is "console", not an operator) is refused; operators are
// rotated from the console with admin.operator.password. The current password
// is required even though the session is authenticated, so a stolen session
// cannot take the account over, and the change clears MustChangePassword.
func makeAdminSelfPassword(d operatorDeps) cmdsys.HandlerFunc {
	return func(ctx context.Context, env *cmdsys.Env, raw any) (any, error) {
		args, ok := raw.(adminSelfPasswordArgs)
		if !ok {
			return nil, fmt.Errorf("%s: bad args type %T", selfPasswordVerb, raw)
		}
		if env == nil || env.Caller.Source != cmdsys.SourceAdminHTTP {
			return nil, fmt.Errorf("%s: only an admin dashboard session can change its own password; use admin.operator.password", selfPasswordVerb)
		}
		username := strings.ToLower(env.Caller.ID)
		op, err := d.repo.GetByUsername(ctx, username)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", selfPasswordVerb, err)
		}
		match, err := auth.VerifyPassword(args.Current, op.PasswordHash)
		if errors.Is(err, auth.ErrArgonBusy) {
			logOperator(d.log, "self-password-busy user=%s reason=argon2id-saturated", username)
			return nil, fmt.Errorf("%s: %w", selfPasswordVerb, err)
		}
		if !match {
			logOperator(d.log, "self-password-fail user=%s reason=bad-current-password", username)
			return nil, fmt.Errorf("%s: current password is incorrect", selfPasswordVerb)
		}
		if len(args.New) < minOperatorPasswordLen {
			return nil, fmt.Errorf("%s: new password must be at least %d characters", selfPasswordVerb, minOperatorPasswordLen)
		}
		if args.New == args.Current {
			return nil, fmt.Errorf("%s: new password must differ from the current one", selfPasswordVerb)
		}
		hash, err := hashOperatorPassword(d.log, selfPasswordVerb, args.New)
		if err != nil {
			return nil, err
		}
		if err := d.repo.UpdatePasswordHash(ctx, username, hash, false); err != nil {
			return nil, fmt.Errorf("%s: %w", selfPasswordVerb, err)
		}
		logOperator(d.log, "self-password user=%s must_change_password_cleared=%t", username, op.MustChangePassword)
		// The caller's own session goes too: the SPA signs back in with the
		// new password, which is also what lifts a must-change-password
		// session to a full one.
		if err := revokeOperatorSessions(d, selfPasswordVerb, username); err != nil {
			return nil, err
		}
		return &adminSelfPasswordResult{Username: username}, nil
	}
}

// hashOperatorPassword hashes an operator password with the operator
// argon2id parameters. A rejection by the saturated process-wide argon2id
// bound is logged and returned wrapping auth.ErrArgonBusy, so the caller sees
// "retry", not a failure of the password itself.
func hashOperatorPassword(log *logger.Logger, verb, password string) (string, error) {
	hash, err := auth.HashPassword(password, auth.DefaultArgonParams())
	if errors.Is(err, auth.ErrArgonBusy) {
		logOperator(log, "%s rejected: argon2id saturated", verb)
	}
	if err != nil {
		return "", fmt.Errorf("%s: hash password: %w", verb, err)
	}
	return hash, nil
}

// logOperator logs an operator-account event under the admin category. It
// goes to the admin server's logger, not the dispatcher's Env.Logger: the
// process dispatcher is built with a detached logger whose categories are
// all off, so a line logged there reaches no one.
func logOperator(log *logger.Logger, format string, args ...any) {
	if log != nil {
		log.Log("admin", format, args...)
	}
}

// revokeOperatorSessions ends every admin session username holds, after verb
// deleted the operator or changed their password, so no session outlives the
// account or the credential it was opened with. It runs after the operator
// table changed, so a sign-in that starts afterwards meets the new state.
// The count is logged; tokens never are. A failure is returned: the account
// change has happened, but the operator must know sessions may survive it.
func revokeOperatorSessions(d operatorDeps, verb, username string) error {
	n, err := d.sessions.DeleteByUsername(username)
	if err != nil {
		logOperator(d.log, "%s user=%s sessions-revoke-failed: %v", verb, username, err)
		return fmt.Errorf("%s: %s changed, but revoking their sessions failed: %w", verb, username, err)
	}
	logOperator(d.log, "%s user=%s sessions_revoked=%d", verb, username, n)
	return nil
}

func makeAdminOperatorList(d operatorDeps) cmdsys.HandlerFunc {
	return func(ctx context.Context, env *cmdsys.Env, raw any) (any, error) {
		if _, ok := raw.(adminOperatorListArgs); !ok && raw != nil {
			return nil, fmt.Errorf("admin.operator.list: bad args type %T", raw)
		}
		ops, err := d.repo.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("admin.operator.list: %w", err)
		}
		rows := make([]adminOperatorListRow, 0, len(ops))
		for _, op := range ops {
			rows = append(rows, adminOperatorListRow{
				Username:  op.Username,
				Grants:    slices.Clone(op.Grants),
				CreatedAt: op.CreatedAt.UTC().Format(time.RFC3339),
				UpdatedAt: op.UpdatedAt.UTC().Format(time.RFC3339),
			})
		}
		return &adminOperatorListResult{Operators: rows}, nil
	}
}
