package deployments

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"

	"github.com/analitika-tech/mylab/internal/master/output"
	"github.com/analitika-tech/mylab/internal/master/rbac"
	"github.com/analitika-tech/mylab/internal/master/store/queries"
)

func noRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}

// appendLine appends the line to the output of the project's deployment,
// through q: on a line of its own, as the next chunk.
func appendLine(ctx context.Context, q *queries.Queries, projectID, id, line string) error {
	last, err := q.LastDeploymentOutput(ctx, queries.LastDeploymentOutputParams{ProjectID: projectID, DeploymentID: id})
	if err != nil {
		return err
	}
	text, seq := line+"\n", int64(1)
	if len(last) > 0 {
		seq = last[0].Seq + 1
		if last[0].LastChar != "\n" {
			text = "\n" + text
		}
	}
	err = q.AppendDeploymentOutput(ctx, queries.AppendDeploymentOutputParams{
		ProjectID: projectID, DeploymentID: id, Seq: seq, Text: text,
	})
	if err != nil {
		return err
	}
	return q.AddDeploymentOutputBytes(ctx, queries.AddDeploymentOutputBytesParams{
		ProjectID: projectID, ID: id, N: int64(len(text)),
	})
}

// deploymentOutput is the output of a deployment in the database: the
// store and the reader of its chunks.
type deploymentOutput struct {
	s             *Service
	projectID, id string
}

// outputStore returns the store of the output of the project's deployment
// with the ID.
func (s *Service) outputStore(projectID, id string) *deploymentOutput {
	return &deploymentOutput{s: s, projectID: projectID, id: id}
}

// Append stores the chunk, and adds its size to the deployment's, in one
// transaction.
func (o *deploymentOutput) Append(ctx context.Context, c output.Chunk, truncated bool) error {
	if o.s.appendHook != nil {
		if err := o.s.appendHook(c); err != nil {
			return err
		}
	}
	return o.s.DB.WriteTx(ctx, func(ctx context.Context, q *queries.Queries) error {
		err := q.AppendDeploymentOutput(ctx, queries.AppendDeploymentOutputParams{
			ProjectID: o.projectID, DeploymentID: o.id, Seq: c.Seq, Text: c.Text,
		})
		if err != nil {
			return err
		}
		var flag int64
		if truncated {
			flag = 1
		}
		return q.AddDeploymentOutputBytes(ctx, queries.AddDeploymentOutputBytesParams{
			ProjectID: o.projectID, ID: o.id, N: int64(len(c.Text)), Truncated: flag,
		})
	})
}

// Chunks returns up to limit of the stored chunks after the one numbered
// after.
func (o *deploymentOutput) Chunks(ctx context.Context, after int64, limit int) ([]output.Chunk, error) {
	rows, err := o.s.DB.Read().ListDeploymentOutput(ctx, queries.ListDeploymentOutputParams{
		ProjectID: o.projectID, DeploymentID: o.id, AfterSeq: after, RowLimit: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("deployments: read the output of the deployment %s: %w", o.id, err)
	}
	chunks := make([]output.Chunk, len(rows))
	for i, row := range rows {
		chunks[i] = output.Chunk{Seq: row.Seq, Text: row.Text}
	}
	return chunks, nil
}

// Output is the output of a deployment, which Service.Output opens for
// reading.
type Output struct {
	o *deploymentOutput
}

// Output returns the output of the project's deployment with the ID. The
// caller needs deployments.read. Another project's is ErrNotFound.
func (s *Service) Output(ctx context.Context, projectID, id string) (*Output, error) {
	if err := s.RBAC.CheckProject(ctx, rbac.DeploymentsRead, projectID); err != nil {
		return nil, err
	}
	if _, err := s.get(ctx, s.DB.Read(), projectID, id); err != nil {
		return nil, err
	}
	return &Output{o: s.outputStore(projectID, id)}, nil
}

// Follow sends the deployment's output to send, a chunk at a time, after
// the one numbered after: the stored chunks, then the live ones, until the
// deployment has finished, and returns it as it ended. send gets each chunk
// once, in order, as one unit, so that a replay sends what the live stream
// did. It returns early with the error of send, or ctx's cause once ctx is
// done.
func (out *Output) Follow(ctx context.Context, after int64, send func(output.Chunk) error) (Deployment, error) {
	o := out.o
	o.s.mu.Lock()
	var stream *output.Stream
	if a := o.s.active[o.id]; a != nil {
		stream = a.stream
	}
	o.s.mu.Unlock()
	// A deployment that this process doesn't execute has finished: its
	// output is complete.
	if _, err := output.Follow(ctx, o, stream, after, send); err != nil {
		return Deployment{}, err
	}
	d, err := o.s.get(ctx, o.s.DB.Read(), o.projectID, o.id)
	if err != nil {
		return Deployment{}, err
	}
	if !d.Finished() {
		return Deployment{}, fmt.Errorf("deployments: the output of the deployment %s ended, and it's %s", o.id, d.Status)
	}
	return d, nil
}

// WriteText writes the deployment's stored output to w, as it is so far.
func (out *Output) WriteText(ctx context.Context, w io.Writer) error {
	var after int64
	for {
		chunks, err := out.o.Chunks(ctx, after, 64)
		if err != nil {
			return err
		}
		for _, c := range chunks {
			if _, err := io.WriteString(w, c.Text); err != nil {
				return err
			}
			after = c.Seq
		}
		if len(chunks) < 64 {
			return nil
		}
	}
}
