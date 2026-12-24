package rbac

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// firstSeeded are the permissions that the seeded roles' definitions held
// when RBAC-01 first seeded a database (6e7a089): every database seeded
// since has them.
var firstSeeded = map[string][]Permission{
	ProjectCreatorRole: {ProjectsCreate},
	ViewerRole: {ProjectRead, MembersRead, SSHKeysRead, ServersRead, RegistriesRead, VariablesRead, PlaybooksRead,
		PlaybookRunsRead, WorkersRead, StacksRead, DeploymentsRead, MonitoringRead},
	OperatorRole: {ProjectRead, MembersRead, SSHKeysRead, ServersRead, RegistriesRead, VariablesRead, PlaybooksRead,
		PlaybookRunsRead, WorkersRead, StacksRead, DeploymentsRead, MonitoringRead, LogsRead, PlaybookRunsExecute,
		PlaybookRunsCancel, DeploymentsCreate, DeploymentsCancel, ContainerSessionsCreate},
	// Every project permission of the catalog of then, but project.delete
	// and members.manage.
	MaintainerRole: {ProjectRead, ProjectUpdate, MembersRead, AuditRead, SSHKeysRead, SSHKeysCreate, SSHKeysUpdate,
		SSHKeysDelete, ServersRead, ServersCreate, ServersUpdate, ServersDelete, RegistriesRead, RegistriesCreate,
		RegistriesUpdate, RegistriesDelete, VariablesRead, VariablesReadValues, VariablesCreate, VariablesUpdate,
		VariablesDelete, PlaybooksRead, PlaybooksCreate, PlaybooksUpdate, PlaybooksDelete, PlaybookRunsRead,
		PlaybookRunsExecute, PlaybookRunsCancel, JoinTokensManage, WorkersRead, WorkersManage, StacksRead, StacksCreate,
		StacksUpdate, StacksDelete, StacksUndeploy, DeploymentsRead, DeploymentsCreate, DeploymentsCancel,
		MonitoringRead, LogsRead, ContainerSessionsCreate, ContainerSessionsManage},
}

// grantedByMigration are the permissions that the seeded roles'
// definitions gained after RBAC-01, by the migration that gives them to the
// seeded roles of a database seeded before (RBAC-08). Seeding is once only,
// so a permission added to a seeded role's definition without such a
// migration reaches new databases alone.
var grantedByMigration = map[Permission]string{
	WebhooksManage:     "00033_seeded_role_permissions.sql",
	NamespacesRead:     "00033_seeded_role_permissions.sql",
	NamespacesManage:   "00033_seeded_role_permissions.sql",
	ResourcesRead:      "00033_seeded_role_permissions.sql",
	ResourcesCreate:    "00033_seeded_role_permissions.sql",
	ResourcesUpdate:    "00033_seeded_role_permissions.sql",
	ResourcesDelete:    "00033_seeded_role_permissions.sql",
	ResourcesUndeploy:  "00033_seeded_role_permissions.sql",
	ServersExec:        "00034_server_execs.sql",
	AlertsRead:         "00035_alerts.sql",
	AlertsChecksManage: "00038_alert_checks.sql",
	GitBindingsManage:  "00040_git.sql",
	NotesRead:          "00045_notes.sql",
	NotesManage:        "00045_notes.sql",
	JobsRead:           "00053_jobs.sql",
	JobsManage:         "00053_jobs.sql",
}

// Every permission of a seeded role's definition reaches the databases
// seeded before it (RBAC-08): it was in the role when RBAC-01 first seeded
// one, or a migration gives it to that seeded role, by name. A ticket that
// adds a permission to a seeded role adds that migration, and lists it in
// grantedByMigration, or this fails.
func TestSeededPermissionsReachOlderDatabases(t *testing.T) {
	migrations := filepath.Join("..", "store", "migrations")
	for _, r := range defaultRoles {
		if r.kind != Seeded {
			continue
		}
		for _, p := range r.permissions {
			if slices.Contains(firstSeeded[r.name], p) {
				continue
			}
			file, ok := grantedByMigration[p]
			if !ok {
				t.Errorf("the seeded role %s holds %s, which no migration gives to the databases seeded before it: add "+
					"one that gives it to the seeded %s, as 00033_seeded_role_permissions.sql does, and list it in "+
					"grantedByMigration", r.name, p, r.name)
				continue
			}
			b, err := os.ReadFile(filepath.Join(migrations, file)) //nolint:gosec // G304: a migration of the table above.
			if err != nil {
				t.Errorf("the migration of %s: %v", p, err)
				continue
			}
			if sql := string(b); !strings.Contains(sql, "'"+r.name+"'") || !strings.Contains(sql, "'"+string(p)+"'") {
				t.Errorf("%s doesn't give %s to the seeded %s", file, p, r.name)
			}
		}
	}
}
