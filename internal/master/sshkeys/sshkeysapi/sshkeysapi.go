// Package sshkeysapi is the HTTP API of the SSH keys of the projects
// (DESIGN §5, §6.1): their operations, which package sshkeys serves. No
// operation returns a private key.
package sshkeysapi

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/analitika-tech/mylab/internal/master/api"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/sshkeys"
)

// The paths of the operations.
const (
	// SSHKeysPath is the path of a project's SSH keys.
	SSHKeysPath = api.ProjectPath + "/ssh-keys"
	// SSHKeyPath is the path of an SSH key of a project.
	SSHKeyPath = SSHKeysPath + "/{ssh_key_id}"
)

// SSHKey is an SSH key as the API shows it: with its public key, and never
// its private key.
type SSHKey struct {
	ID          string    `json:"id" doc:"The key's ID."`
	Name        string    `json:"name" doc:"The key's name, 1 to 100 characters, unique in the project."`
	Description string    `json:"description" doc:"What the key is for, in markdown, up to 10,000 characters: empty for none."`
	KeyType     string    `json:"key_type" enum:"ssh-ed25519,ecdsa-sha2-nistp256,ecdsa-sha2-nistp384,ecdsa-sha2-nistp521,ssh-rsa" doc:"The key's type, as SSH names it."`
	PublicKey   string    `json:"public_key" doc:"The public key, as one authorized_keys line, whose comment is mylab:<id>: the line that a server's ~/.ssh/authorized_keys needs for the master to sign in with the key." example:"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILzReP93wnv9z6RhbPm9EMEDHgF4+7DrNQN3lv2ymEUh mylab:019ae182-3c00-7a1b-8c2d-3e4f5a6b7c8d"`
	Fingerprint string    `json:"fingerprint" doc:"The SHA-256 fingerprint of the public key, as ssh-keygen -l prints it." example:"SHA256:5BLp2A+frSsG2w1CR3QO+naA6PRJ/HGdwAPN07Thcr8"`
	CreatedAt   time.Time `json:"created_at" doc:"When the key was created."`
	CreatedBy   string    `json:"created_by" doc:"The ID of the user who created the key, by generating or importing it."`
	UpdatedAt   time.Time `json:"updated_at" doc:"When the key's name or description last changed."`
	UpdatedBy   string    `json:"updated_by" doc:"The ID of the user who last changed them."`
}

// SSHKeyOf returns k as the API shows it.
func SSHKeyOf(k sshkeys.Key) SSHKey {
	return SSHKey{
		ID:          k.ID,
		Name:        k.Name,
		Description: k.Description,
		KeyType:     k.Type,
		PublicKey:   k.PublicKey,
		Fingerprint: k.Fingerprint,
		CreatedAt:   k.CreatedAt.UTC(),
		CreatedBy:   k.CreatedBy,
		UpdatedAt:   k.UpdatedAt.UTC(),
		UpdatedBy:   k.UpdatedBy,
	}
}

// CreateSSHKeyRequest is the body of POST
// /api/v1/projects/{project_id}/ssh-keys: a name, and either generate: true
// or a private key to import.
type CreateSSHKeyRequest struct {
	Name        string `json:"name" doc:"The key's name: 1 to 100 characters, trimmed of whitespace, unique in the project." example:"deploy"`
	Description string `json:"description,omitempty" required:"false" doc:"What the key is for, in markdown, up to 10,000 characters."`
	Generate    bool   `json:"generate,omitempty" required:"false" doc:"true generates a new Ed25519 key. Send either generate: true or a private_key, not both."`
	// PrivateKey is decoded into memory that the API wipes when the request
	// ends.
	PrivateKey api.Secret `json:"private_key,omitempty" required:"false" doc:"The private key to import, with its line breaks: one PEM block of an Ed25519 key, an ECDSA key on P-256, P-384 or P-521, or an RSA key of at least 2048 bits, in the OpenSSH, PKCS #1, PKCS #8 or SEC 1 format, as ssh-keygen and openssl write them, of at most 16 KiB. It must have no passphrase. The master stores it in OpenSSH's format, encrypted, and never returns it."`
}

// UpdateSSHKeyRequest is the body of PATCH
// /api/v1/projects/{project_id}/ssh-keys/{ssh_key_id}: the fields that it
// holds change, and the others stay as they are. The key material never
// changes.
type UpdateSSHKeyRequest struct {
	Name        *string `json:"name,omitempty" required:"false" doc:"The new name: 1 to 100 characters, trimmed of whitespace, unique in the project." example:"deploy"`
	Description *string `json:"description,omitempty" required:"false" doc:"The new description, in markdown, up to 10,000 characters: empty for none."`
}

type listSSHKeysInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	api.ListParams
}

type listSSHKeysOutput struct {
	Body api.Page[SSHKey]
}

type createSSHKeyInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	Body      CreateSSHKeyRequest
}

type sshKeyInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	SSHKeyID  string `path:"ssh_key_id" doc:"The SSH key's ID."`
}

type updateSSHKeyInput struct {
	ProjectID string `path:"project_id" doc:"The project's ID."`
	SSHKeyID  string `path:"ssh_key_id" doc:"The SSH key's ID."`
	Body      UpdateSSHKeyRequest
}

type sshKeyOutput struct {
	Body SSHKey
}

// SSHKeyWithNotes is an SSH key as its get shows it: with the notes that reference it (NOTE-03).
type SSHKeyWithNotes struct {
	SSHKey
	api.Notes
}

type sshKeyWithNotesOutput struct {
	Body SSHKeyWithNotes
}

// RegisterSSHKeys registers on a the operations of the SSH keys of the
// projects, which s serves. s is nil when a serves no requests, as for the
// OpenAPI document.
func RegisterSSHKeys(a *api.API, s *sshkeys.Service) {
	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "list-ssh-keys",
			Method:      http.MethodGet,
			Path:        SSHKeysPath,
			Summary:     "List a project's SSH keys",
			Description: "Lists the project's SSH keys, in the order of their IDs, with their public keys: never their " +
				"private keys.",
			Tags:   []string{"SSH keys"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.SSHKeysRead),
	}, func(ctx context.Context, in *listSSHKeysInput) (*listSSHKeysOutput, error) {
		after, err := in.After()
		if err != nil {
			return nil, err
		}
		list, err := s.List(ctx, in.ProjectID, after, in.Limit+1)
		if err != nil {
			return nil, err
		}
		items := make([]SSHKey, len(list))
		for i, k := range list {
			items[i] = SSHKeyOf(k)
		}
		return &listSSHKeysOutput{Body: api.NewPage(items, in.Limit, func(k SSHKey) string { return k.ID })}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "create-ssh-key",
			Method:      http.MethodPost,
			Path:        SSHKeysPath,
			Summary:     "Create an SSH key",
			Description: "Creates an SSH key with which the master signs in to the project's servers: a new Ed25519 key " +
				"with generate: true, or the private_key that the request imports. Sending both, or neither, is a 422 " +
				"validation_failed. A private key of a type that the master doesn't accept, such as DSA or RSA of " +
				"fewer than 2048 bits, is a 422 ssh_key_unsupported, which names the type, one protected by a " +
				"passphrase a 422 ssh_key_passphrase_protected, since the master has no one to ask for the passphrase " +
				"when it uses the key, and anything that isn't a private key a 422 ssh_key_invalid. A name that " +
				"another key of the project has is a 409 ssh_key_name_taken. Either way, the master stores the " +
				"private key in OpenSSH's format, encrypted, and never returns it. The response gives the public " +
				"key, whose comment is mylab:<id>, for the servers' authorized_keys.",
			Tags:          []string{"SSH keys"},
			Errors:        []int{http.StatusNotFound, http.StatusConflict},
			DefaultStatus: http.StatusCreated,
		},
		Permission: string(rbac.SSHKeysCreate),
	}, func(ctx context.Context, in *createSSHKeyInput) (*sshKeyOutput, error) {
		// The service reads the private key, which the API wipes when the
		// request ends, and doesn't keep it.
		k, err := s.Create(ctx, in.ProjectID, sshkeys.NewKey{
			Name:        in.Body.Name,
			Description: in.Body.Description,
			Generate:    in.Body.Generate,
			PrivateKey:  in.Body.PrivateKey.Value,
		})
		if err != nil {
			return nil, err
		}
		return &sshKeyOutput{Body: SSHKeyOf(k)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "get-ssh-key",
			Method:      http.MethodGet,
			Path:        SSHKeyPath,
			Summary:     "Get an SSH key",
			Description: "Returns the SSH key, with its public key, never its private key, and the notes that " +
				"reference it. A key of another project is a 404 ssh_key_not_found, as is one that doesn't exist.",
			Tags:   []string{"SSH keys"},
			Errors: []int{http.StatusNotFound},
		},
		Permission: string(rbac.SSHKeysRead),
	}, func(ctx context.Context, in *sshKeyInput) (*sshKeyWithNotesOutput, error) {
		k, err := s.Get(ctx, in.ProjectID, in.SSHKeyID)
		if err != nil {
			return nil, err
		}
		linked, err := a.LinkedNotes(ctx, in.ProjectID, sshkeys.TargetType, k.ID)
		if err != nil {
			return nil, err
		}
		return &sshKeyWithNotesOutput{Body: SSHKeyWithNotes{SSHKey: SSHKeyOf(k), Notes: linked}}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "update-ssh-key",
			Method:      http.MethodPatch,
			Path:        SSHKeyPath,
			Summary:     "Update an SSH key",
			Description: "Renames the SSH key, or changes its description. The key material never changes: to rotate " +
				"a key, create a new one, point the servers at it, and then delete the old one. A name that another " +
				"key of the project has is a 409 ssh_key_name_taken.",
			Tags:   []string{"SSH keys"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.SSHKeysUpdate),
	}, func(ctx context.Context, in *updateSSHKeyInput) (*sshKeyOutput, error) {
		k, err := s.Update(ctx, in.ProjectID, in.SSHKeyID, sshkeys.Update{
			Name:        in.Body.Name,
			Description: in.Body.Description,
		})
		if err != nil {
			return nil, err
		}
		return &sshKeyOutput{Body: SSHKeyOf(k)}, nil
	})

	api.Register(a, api.Operation{
		Operation: huma.Operation{
			OperationID: "delete-ssh-key",
			Method:      http.MethodDelete,
			Path:        SSHKeyPath,
			Summary:     "Delete an SSH key",
			Description: "Deletes the SSH key, with its encrypted private key. A key that servers use is a 409 " +
				"ssh_key_in_use, whose errors list the servers, in the order of their names, as servers[0].id, " +
				"servers[0].name, servers[1].id, and so on: give them another SSH key, or delete them, first.",
			Tags:   []string{"SSH keys"},
			Errors: []int{http.StatusNotFound, http.StatusConflict},
		},
		Permission: string(rbac.SSHKeysDelete),
	}, func(ctx context.Context, in *sshKeyInput) (*struct{}, error) {
		if err := s.Delete(ctx, in.ProjectID, in.SSHKeyID); err != nil {
			return nil, err
		}
		return &struct{}{}, nil
	})
}
