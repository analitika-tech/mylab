package labctl

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/analitika-tech/mylab/internal/labctl/api"
	"github.com/analitika-tech/mylab/internal/labctl/client"
)

// The columns of a bare-metal project's servers' containers.
var (
	containerCols = cols("NAME name, SERVER server.name, COMPOSE_PROJECT compose.project, STATE state, HEALTH health, PORTS ports, " +
		"RESTARTS restart_count, STARTED started_at, IMAGE image")
	containerInfo = cols("Name name, ID id, Server server.name, Compose_project compose.project, Compose_service compose.service, " +
		"Image image, State state, Health health, Exit_code exit_code, Ports ports, Restarts restart_count, Created created_at, " +
		"Started started_at, Finished finished_at")
)

// containerCommands are the containers of a bare-metal project's servers
// (P45).
func containerCommands() *command {
	return group("container", "The containers of a bare-metal project's servers",
		containerListCommand(),
		containerGetCommand(),
		containerLogsCommand(),
		containerRestartCommand(),
		containerExecCommand(),
	)
}

func containerListCommand() *command {
	var (
		server, compose, state, cursor string
		limit                          int
	)
	return &command{
		name: "list", summary: "List the containers of the servers, stopped ones included",
		ops: []string{"list-containers"}, shows: containerCols,
		doc: `Each server is asked now. One that can't say what it runs is named on stderr,
with why and what to do; when none can, labctl exits with 3. myLab doesn't
create, start, stop or delete containers.`,
		flags: func(fs *flag.FlagSet) {
			serverFlag(fs, &server)
			fs.StringVar(&compose, "compose-project", "", "only the containers of this Compose `project`, or, with -, of none")
			fs.StringVar(&state, "state", "", "only the containers in this `state`: created, running, paused, restarting, removing, exited or dead")
			fs.IntVar(&limit, "limit", 0, "print one page, of up to this `number` of items, from 1 to 200; a table has every page without it")
			fs.StringVar(&cursor, "cursor", "", "start after the page whose next_cursor this `cursor` was")
		},
		run: func(ctx context.Context, a *app, in call) error {
			q := url.Values{}
			if server != "" {
				id, err := a.resolve(ctx, "server", server)
				if err != nil {
					return err
				}
				q.Set("server_id", id)
			}
			if compose != "" {
				q.Set("compose_project", compose)
			}
			if state != "" {
				q.Set("state", state)
			}
			if in.set["limit"] {
				q.Set("limit", strconv.Itoa(limit))
			}
			if in.set["cursor"] {
				q.Set("cursor", cursor)
			}
			if a.opts.output == "table" && !in.set["limit"] && !in.set["cursor"] {
				items, servers, err := a.containers(ctx, q)
				if err != nil {
					return err
				}
				if err := a.containerTable(items, servers); err != nil {
					return err
				}
				return a.silentServers(servers)
			}
			res, err := a.do(ctx, "list-containers", nil, q, nil, "")
			if err != nil {
				return err
			}
			v, err := decode(res.Body)
			if err != nil {
				return err
			}
			items, _ := lookup(v, "items").([]any)
			if done, err := a.printJSON(res.Body); err != nil {
				return err
			} else if servers, _ := lookup(v, "servers").([]any); !done {
				if err := a.containerTable(items, servers); err != nil {
					return err
				}
			}
			if next, _ := lookup(v, "next_cursor").(string); next != "" {
				a.notef("There are more: add --cursor %s for the next page.", next)
			}
			servers, _ := lookup(v, "servers").([]any)
			return a.silentServers(servers)
		},
	}
}

// containerTable prints the containers, but nothing when no server could say
// which it has: a table without rows would say that there are none.
func (a *app) containerTable(items, servers []any) error {
	if len(servers) > 0 && !slices.ContainsFunc(servers, func(s any) bool { return lookup(s, "error") == nil }) {
		return nil
	}
	return a.table(containerCols, items)
}

// silentServers names the servers that couldn't say what they run, on
// stderr, and returns an error when none could.
func (a *app) silentServers(servers []any) error {
	silent := 0
	for _, s := range servers {
		if lookup(s, "truncated") == true {
			a.notef("%s has more containers than labctl can list.", cell(lookup(s, "name")))
		}
		if lookup(s, "error") == nil {
			continue
		}
		silent++
		a.notef("%s: %s: %s", cell(lookup(s, "name")), cell(lookup(s, "error.code")), cell(lookup(s, "error.message")))
	}
	if silent > 0 && silent == len(servers) {
		return errors.New("no server could say which containers it has")
	}
	return nil
}

// containers returns every container that the query selects, and the servers
// that were asked.
func (a *app) containers(ctx context.Context, q url.Values) (items, servers []any, err error) {
	q.Set("limit", "200")
	for range maxPages {
		res, err := a.do(ctx, "list-containers", nil, q, nil, "")
		if err != nil {
			return nil, nil, err
		}
		v, err := decode(res.Body)
		if err != nil {
			return nil, nil, err
		}
		page, _ := lookup(v, "items").([]any)
		items = append(items, page...)
		servers, _ = lookup(v, "servers").([]any)
		next, _ := lookup(v, "next_cursor").(string)
		if next == "" {
			return items, servers, nil
		}
		q.Set("cursor", next)
	}
	return nil, nil, fmt.Errorf("the list has more than %d pages: narrow it down, or read it with --limit and --cursor", maxPages)
}

// serverFlag defines --server, of a container's commands.
func serverFlag(fs *flag.FlagSet, server *string) {
	fs.StringVar(server, "server", "", "the `server` of the container, by its name or ID, which a name on several servers needs")
}

// container returns the parameters of the path of the container that value
// names, by its name, its ID or the ID's first 12 digits or more, on the
// server, when one is given. Names aren't unique among servers: one that
// several have is an error that asks for --server.
func (a *app) container(ctx context.Context, value, server string) (map[string]string, error) {
	q := url.Values{}
	if server != "" {
		id, err := a.resolve(ctx, "server", server)
		if err != nil {
			return nil, err
		}
		q.Set("server_id", id)
	}
	if value == "" {
		return nil, usagef("the container's name is empty")
	}
	items, servers, err := a.containers(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("find the container %q: %w", value, err)
	}
	var found []map[string]string
	var on []string
	for _, it := range items {
		id, _ := lookup(it, "id").(string)
		if lookup(it, "name") != value && (len(value) < 12 || !strings.HasPrefix(id, value)) {
			continue
		}
		srv, _ := lookup(it, "server.id").(string)
		found = append(found, map[string]string{"server_id": srv, "container_id": id})
		on = append(on, cell(lookup(it, "server.name")))
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		// A server that didn't answer may have it.
		if err := a.silentServers(servers); err != nil {
			return nil, err
		}
		return nil, &notFoundError{what: "container", value: value}
	}
	return nil, fmt.Errorf("%d containers are called %q, on %s: name the server with --server", len(found), value, strings.Join(on, ", "))
}

const containerArg = "A container is named by its name, or its ID, or the ID's first 12 digits."

func containerGetCommand() *command {
	var server string
	return &command{
		name: "get", args: "<container>", nargs: 1, summary: "Get a container", doc: containerArg,
		ops: []string{"get-container"}, shows: containerInfo,
		flags: func(fs *flag.FlagSet) { serverFlag(fs, &server) },
		run: func(ctx context.Context, a *app, in call) error {
			c, err := a.container(ctx, in.args[0], server)
			if err != nil {
				return err
			}
			res, err := a.do(ctx, "get-container", c, nil, nil, "")
			if err != nil {
				return err
			}
			return a.printResource(res.Body, containerInfo, nil)
		},
	}
}

func containerRestartCommand() *command {
	var server string
	return &command{
		name: "restart", args: "<container>", nargs: 1, summary: "Restart a running container",
		doc: containerArg + ` It restarts as with
docker restart, and labctl prints it once it runs again. One that's stopped is
refused: myLab doesn't start a container.`,
		ops: []string{"restart-container"}, shows: containerInfo,
		flags: func(fs *flag.FlagSet) { serverFlag(fs, &server) },
		run: func(ctx context.Context, a *app, in call) error {
			c, err := a.container(ctx, in.args[0], server)
			if err != nil {
				return err
			}
			res, err := a.do(ctx, "restart-container", c, nil, nil, "labctl container get "+in.args[0])
			if err != nil {
				return err
			}
			return a.printResource(res.Body, containerInfo, nil)
		},
	}
}

func containerLogsCommand() *command {
	var (
		follow, timestamps, download bool
		tail                         int
		since, until, server         string
		streams                      stringList
	)
	return &command{
		name: "logs", args: "<container>", nargs: 1, summary: "Print a container's logs, and follow them with --follow",
		ops: []string{"stream-container-logs", "download-container-logs"},
		doc: containerArg + ` What it wrote to
stderr goes to stderr. A stopped container's logs print too.`,
		flags: func(fs *flag.FlagSet) {
			serverFlag(fs, &server)
			fs.BoolVar(&follow, "follow", false, "print the new lines too, until Ctrl-C")
			fs.IntVar(&tail, "tail", 200, "start with this `number` of the latest lines")
			fs.StringVar(&since, "since", "", "only the lines from this `time`, in RFC 3339, or this long ago, such as 1h")
			fs.StringVar(&until, "until", "", "only the lines until this `time`, as --since: with --tail, the latest before it")
			fs.Var(&streams, "stream", "only `stdout` or stderr")
			fs.BoolVar(&timestamps, "timestamps", false, "start each line with its time")
			fs.BoolVar(&download, "download", false, "print every line that Docker has, as <time> <stream> <text>")
		},
		run: func(ctx context.Context, a *app, in call) error {
			if download && (follow || timestamps) {
				return usagef("--download has no --follow or --timestamps")
			}
			params, err := a.container(ctx, in.args[0], server)
			if err != nil {
				return err
			}
			if params["project_id"], err = a.projectID(ctx); err != nil {
				return err
			}
			c, err := a.api()
			if err != nil {
				return err
			}
			q := url.Values{}
			if since != "" {
				q.Set("since", since)
			}
			if until != "" {
				q.Set("until", until)
			}
			if len(streams) > 0 {
				q["stream"] = streams
			}
			if download {
				if in.set["tail"] {
					q.Set("tail", strconv.Itoa(tail))
				}
				return c.Copy(ctx, client.Request{Op: api.ByID("download-container-logs"), Params: params, Query: q}, a.Stdout)
			}
			q.Set("tail", strconv.Itoa(tail))
			q.Set("follow", strconv.FormatBool(follow))
			p := &logPrinter{a: a, timestamps: timestamps}
			return c.Stream(ctx, client.Request{Op: api.ByID("stream-container-logs"), Params: params, Query: q}, p.event)
		},
	}
}

func containerExecCommand() *command {
	var user, workdir, server string
	var noTTY bool
	return &command{
		name: "exec", args: "<container> [-- <command> [argument ...]]", nargs: 1, rest: true,
		summary: "Run a command in a running container, or a shell without one",
		ops:     []string{"open-container-session"},
		doc: containerArg + ` The command
runs as it is, not through a shell. It has a TTY when labctl's stdin is a
terminal. labctl exits with the command's exit code, or with 3 when the
session ends otherwise.`,
		flags: func(fs *flag.FlagSet) {
			serverFlag(fs, &server)
			fs.StringVar(&user, "user", "", "run it as this `user` of the container")
			fs.StringVar(&workdir, "workdir", "", "run it in this `directory` of the container")
			fs.BoolVar(&noTTY, "no-tty", false, "run it without a TTY, even when stdin is a terminal")
		},
		run: func(ctx context.Context, a *app, in call) error {
			if in.rest != nil && len(in.rest) == 0 {
				return usagef("there's no command after --")
			}
			open := map[string]any{"type": "open", "tty": a.Terminal != nil && !noTTY}
			if len(in.rest) > 0 {
				open["command"] = in.rest
			}
			if user != "" {
				open["user"] = user
			}
			if workdir != "" {
				open["workdir"] = workdir
			}
			params, err := a.container(ctx, in.args[0], server)
			if err != nil {
				return err
			}
			return a.exec(ctx, "open-container-session", params, nil, open)
		},
	}
}
