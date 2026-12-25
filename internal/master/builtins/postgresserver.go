package builtins

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/analitika-tech/mylab/internal/master/apperr"
	"github.com/analitika-tech/mylab/internal/master/servers"
	"github.com/analitika-tech/mylab/protocol"
)

// PostgresServerKey is postgres-server's key.
const PostgresServerKey = "postgres-server"

// The codes of the refusals of a postgres-server run's target.
const (
	// CodeOneServer is a run of postgres-server that targets more than one
	// server: it sets up one, with no standby.
	CodeOneServer = "one_server_required"
	// CodeDatabaseServerRequired is a run of postgres-server on a server
	// whose cluster role isn't database (RES-09).
	CodeDatabaseServerRequired = "database_server_required"
	// CodeServerHasDocker is a run of postgres-server on a server whose
	// worker says that it has Docker, whose published ports bypass the
	// firewall.
	CodeServerHasDocker = "server_has_docker"
)

// The PostgreSQL settings that postgres-server sets itself, which its
// pg_settings may not change.
var pgOwnedSettings = []string{"listen_addresses", "port", "max_connections", "password_encryption", "archive_mode",
	"archive_command", "archive_timeout", "log_connections", "log_disconnections", "shared_preload_libraries",
	"pgaudit.log", "pgaudit.log_parameter", "data_directory", "hba_file", "ident_file", "unix_socket_directories", "ssl"}

// The names that postgres-server's roles and PostgreSQL's own databases
// have, which no database of its may have.
var pgReservedNames = []string{"postgres", "pgbouncer", "pgbouncer_auth", "monitoring", "template0", "template1"}

// pgReservedConnections are the connections of PostgreSQL's max_connections
// that the databases' max_db_connections leave free, for PgBouncer's
// auth_query, monitoring and the OS user postgres.
const pgReservedConnections = 10

// pgPort is PostgreSQL's own port, on 127.0.0.1, which PgBouncer can't take.
const pgPort = 5432

func intp(n int) *int { return &n }

// postgresParameters are postgres-server's parameters, its run's extra vars
// (RUN-11).
func postgresParameters() []Parameter {
	repos := []string{"s3", "posix"}
	return []Parameter{
		{
			Name: "databases", Type: TypeList, MaxItems: 50,
			Description: "The databases, each with its owner, a role of its name, which signs in with the " +
				"password of its secret variable. May be empty.",
			Items: &Parameter{Type: TypeObject, Fields: []Parameter{
				{
					Name: "name", Type: TypeString, Pattern: `^[a-z][a-z0-9_]{0,62}$`,
					Description: "The database's name, and its owner's: a lowercase letter, then lowercase letters, " +
						"digits and _. Unique, and none of " + andList(pgReservedNames) + ".",
				},
				{
					Name: "password", Type: TypeSecret, Charset: CharsetPrintable,
					Description: "The owner's password: a secret variable, the project's or the platform's, by its " +
						"name. Printable ASCII without spaces, such as from openssl rand -hex 32.",
				},
				{
					Name: "max_db_connections", Type: TypeInt, Default: 10, Min: intp(1), Max: intp(10000),
					Description: "PgBouncer's most connections to the database. All the databases' together are " +
						"pg_max_connections - 10 at most.",
				},
			}},
		},
		{
			Name: "clients", Type: TypeList, MaxItems: 100,
			Description: "The only addresses that reach PgBouncer: ufw opens its port to them, and each database " +
				"lets them in, over TLS. May be empty.",
			Items: &Parameter{Type: TypeObject, Fields: []Parameter{
				{
					Name: "name", Type: TypeString, Pattern: `^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`,
					Description: "The client's name, unique, which the firewall's rules and PgBouncer's hba lines name.",
				},
				{
					Name: "address", Type: TypeString, Format: FormatIPv4CIDR,
					Description: "The client's address, IPv4, or an IPv4 network with its prefix.",
				},
			}},
		},
		{
			Name: "backup", Type: TypeObject,
			Description: "Where pgBackRest keeps the backups, encrypted, with a first full backup, then a full one " +
				"and differential ones by systemd's timers.",
			Fields: []Parameter{
				{
					Name: "repo", Type: TypeEnum, Values: []string{"s3", "posix", "none"},
					Description: "s3, a bucket; posix, a directory, which on the server itself is no backup, for a " +
						"test only; or none: no backups and no WAL archive, for a test only.",
				},
				{
					Name: "cipher_pass", Type: TypeSecret, MinLength: 20, Charset: CharsetLine,
					When: &When{Field: "repo", Values: repos},
					Description: "The repository's encryption key: a secret variable of 20 characters or more. " +
						"Never change it once a backup exists: the backups before it couldn't be read.",
				},
				{
					Name: "s3", Type: TypeObject, When: &When{Field: "repo", Values: []string{"s3"}},
					Description: "The bucket, and a key that may use that bucket alone.",
					Fields: []Parameter{
						{
							Name: "endpoint", Type: TypeString, Pattern: `^[A-Za-z0-9.-]+(:[0-9]{1,5})?$`,
							Description: "The S3 endpoint's host, and its port if it isn't 443, such as s3.example.com.",
						},
						{
							Name: "region", Type: TypeString, Pattern: `^[A-Za-z0-9_-]{1,64}$`,
							Description: "The bucket's region.",
						},
						{
							Name: "bucket", Type: TypeString, Pattern: `^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`,
							Description: "The bucket's name.",
						},
						{
							Name: "uri_style", Type: TypeEnum, Values: []string{"host", "path"}, Default: "host",
							Description: "host, the bucket in the host's name, or path, in the URL's path.",
						},
						{
							Name: "key", Type: TypeSecret, Charset: CharsetLine,
							Description: "The access key's ID: a secret variable.",
						},
						{
							Name: "key_secret", Type: TypeSecret, Charset: CharsetLine,
							Description: "The access key's secret: a secret variable.",
						},
					},
				},
				{
					Name: "path", Type: TypeString, Default: "/var/lib/pgbackrest", Pattern: `^/[A-Za-z0-9_./-]+$`,
					When:        &When{Field: "repo", Values: []string{"posix"}},
					Description: "The directory of a posix repository.",
				},
				{
					Name: "retention_days", Type: TypeInt, Default: 30, Min: intp(1), Max: intp(3650),
					When:        &When{Field: "repo", Values: repos},
					Description: "How many days the full backups are kept.",
				},
				{
					Name: "full_calendar", Type: TypeString, Default: "Sun *-*-* 01:00:00 UTC",
					Pattern: `^[A-Za-z0-9 *:.,/~-]{1,100}$`, When: &When{Field: "repo", Values: repos},
					Description: "When the full backups run, as systemd's OnCalendar says it.",
				},
				{
					Name: "diff_calendar", Type: TypeString, Default: "Mon..Sat *-*-* 01:00:00 UTC",
					Pattern: `^[A-Za-z0-9 *:.,/~-]{1,100}$`, When: &When{Field: "repo", Values: repos},
					Description: "When the differential backups run, as systemd's OnCalendar says it.",
				},
			},
		},
		{
			Name: "listen_interface", Type: TypeString, Optional: true, Pattern: `^[A-Za-z0-9_.:-]{1,15}$`,
			Description: "The interface on whose IPv4 address PgBouncer listens, such as a private network's: " +
				"the default route's by default. Optional.",
		},
		{
			Name: "ssh_from", Type: TypeList, Default: []any{}, MaxItems: 50,
			Items: &Parameter{Type: TypeString, Format: FormatIPv4CIDROrAny},
			Description: "Where else SSH is allowed from: IPv4, IPv4/prefix, or any. SSH from the address that " +
				"myLab signs in from is always allowed.",
		},
		{
			Name: "tls_names", Type: TypeList, Default: []any{}, MaxItems: 20,
			Items: &Parameter{Type: TypeString, Format: FormatDNSName},
			Description: "DNS names for PgBouncer's certificate, besides the listening address. The first is the " +
				"certificate's CN, and the name that clients connect to.",
		},
		{
			Name: "pgbouncer_port", Type: TypeInt, Default: 6432, Min: intp(1024), Max: intp(65535),
			Description: "PgBouncer's port. Not 5432, PostgreSQL's own.",
		},
		{
			Name: "pg_major", Type: TypeInt, Default: 17, Min: intp(17), Max: intp(99),
			Description: "PostgreSQL's major version, from PGDG: 17 or newer.",
		},
		{
			Name: "pg_max_connections", Type: TypeInt, Default: 100, Min: intp(20), Max: intp(10000),
			Description: "PostgreSQL's max_connections.",
		},
		{
			Name: "pg_settings", Type: TypeMap, Default: map[string]any{}, MaxItems: 100,
			KeyPattern: `^[a-z_][a-z0-9_.]{0,62}$`, Items: &Parameter{Type: TypeString, Text: true, MaxLength: 256},
			Description: "PostgreSQL's settings, by name, over the tuning for the server's memory, such as " +
				"work_mem: 16MB. Those that the playbook sets itself are refused: " + andList(pgOwnedSettings) + ".",
		},
		{
			Name: "upgrade", Type: TypeBool, Default: false,
			Description: "Whether to install PGDG's new minor versions, which restarts PostgreSQL and PgBouncer.",
		},
	}
}

// PostgresServer makes a project's one database server a PostgreSQL server
// of its own (RUN-11), with typed parameters. Its run targets one server,
// whose cluster role is database, and whose worker, if it has one, says that
// it has no Docker.
func PostgresServer(cfg ClusterConfig) Builtin {
	return Builtin{
		Key:  PostgresServerKey,
		Name: "PostgreSQL server",
		Description: "Makes the project's database server a PostgreSQL server of its own, outside any cluster: " +
			"PostgreSQL from PGDG's apt repository, whose key it checks by its fingerprint, on 127.0.0.1 alone, " +
			"tuned for the server's memory, with data checksums and pgAudit; PgBouncer as the only way in, on one " +
			"address, TLS required, with a CA that it makes on the server, and one hba line per database and " +
			"client; one owner role per database, whose password, a secret variable, is set only when it differs; " +
			"ufw, with SSH from myLab's address always open; and pgBackRest, encrypted, to S3 or a directory, " +
			"with a first full backup and systemd's timers. It runs on one server whose cluster " +
			"role is database, without Docker, on Debian or Ubuntu. Its dry run works to the end, on a new server " +
			"too, and running it again changes nothing. Its output ends with what a client needs: the address, " +
			"the CA's certificate, and the versions.",
		File:       "postgres-server.yml",
		Parameters: postgresParameters(),
		Check:      checkPostgres,
		Prepare:    cfg.preparePostgres,
	}
}

// checkPostgres checks what postgres-server's playbook asserts beyond the
// types: unique names, none reserved, the connections within PostgreSQL's,
// the settings that it owns, and PgBouncer's port.
func checkPostgres(args map[string]any) []apperr.Detail {
	var out []apperr.Detail
	bad := func(loc, problem string) {
		out = append(out, apperr.Detail{Location: "body.extra_vars." + loc, Message: problem})
	}
	dbs, _ := args["databases"].([]any)
	seen := map[string]bool{}
	total := 0
	for i, d := range dbs {
		db, _ := d.(map[string]any)
		name, _ := db["name"].(string)
		loc := "databases[" + strconv.Itoa(i) + "].name"
		switch {
		case slices.Contains(pgReservedNames, name):
			bad(loc, "is reserved: "+andList(pgReservedNames)+" are")
		case seen[name]:
			bad(loc, "is another database's")
		}
		seen[name] = true
		n, _ := db["max_db_connections"].(int)
		total += n
	}
	maxConn, _ := args["pg_max_connections"].(int)
	if total > maxConn-pgReservedConnections {
		bad("databases", fmt.Sprintf("have %d connections together, which pg_max_connections, %d, leaves %d of",
			total, maxConn, maxConn-pgReservedConnections))
	}
	clients, _ := args["clients"].([]any)
	names := map[string]bool{}
	for i, c := range clients {
		cl, _ := c.(map[string]any)
		name, _ := cl["name"].(string)
		if names[name] {
			bad("clients["+strconv.Itoa(i)+"].name", "is another client's")
		}
		names[name] = true
	}
	settings, _ := args["pg_settings"].(map[string]any)
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range settings {
			if !yield(k) {
				return
			}
		}
	}) {
		if slices.Contains(pgOwnedSettings, name) {
			bad(key("pg_settings", name), "is set by the playbook itself")
		}
		// PostgreSQL's settings file reads a backslash as an escape, so
		// that one at the end would leave the value's quote open.
		if v, _ := settings[name].(string); strings.Contains(v, `\`) {
			bad(key("pg_settings", name), "holds a backslash, which PostgreSQL's settings file reads as an escape")
		}
	}
	if args["pgbouncer_port"] == pgPort {
		bad("pgbouncer_port", "is PostgreSQL's own port")
	}
	return out
}

// preparePostgres refuses a run that targets more than one server, or one
// whose cluster role isn't database, or whose worker says that it has
// Docker. A server without a connected worker can't say: the playbook's
// first task refuses Docker, before it changes anything.
func (cfg ClusterConfig) preparePostgres(ctx context.Context, in Input) (Preparation, error) {
	if len(in.ServerIDs) != 1 {
		return Preparation{}, apperr.New(apperr.Validation, CodeOneServer,
			fmt.Sprintf("postgres-server sets up one server, with no standby, and the run targets %d: name the "+
				"database server with server_ids", len(in.ServerIDs))).
			WithDetails(apperr.Detail{Location: "body.server_ids", Message: "names one server"})
	}
	id := in.ServerIDs[0]
	i := slices.IndexFunc(in.Targets, func(t servers.Target) bool { return t.ID == id })
	if i < 0 {
		return Preparation{}, fmt.Errorf("builtins: the run's server %s isn't among its targets", id)
	}
	t := in.Targets[i]
	if t.ClusterRole != servers.ClusterRoleDatabase {
		return Preparation{}, apperr.New(apperr.Validation, CodeDatabaseServerRequired,
			t.Name+"'s cluster role is "+t.ClusterRole+": postgres-server runs on a database server, in no "+
				"cluster, whose cluster role is database").
			WithDetails(apperr.Detail{Location: "body.server_ids[0]", Message: t.Name + " isn't a database server"})
	}
	if cfg.Worker != nil {
		w, err := cfg.Worker(ctx, in.ProjectID, id)
		if err != nil {
			return Preparation{}, err
		}
		docker := w.Docker == protocol.DockerReady || w.Docker == protocol.DockerUnreachable ||
			(w.Docker == "" && w.EngineVersion != "")
		if w.Connected && docker {
			return Preparation{}, apperr.New(apperr.Validation, CodeServerHasDocker,
				t.Name+" has Docker, whose published ports bypass the firewall: a database server of its own "+
					"runs none").
				WithDetails(apperr.Detail{Location: "body.server_ids[0]", Message: t.Name + " has Docker"})
		}
	}
	return Preparation{}, nil
}
