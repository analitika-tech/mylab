package labctl

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"strconv"

	"github.com/analitika-tech/mylab/internal/labctl/api"
	"github.com/analitika-tech/mylab/internal/labctl/client"
)

// logLine is a line of a service's or a pod's logs, or a piece of a long
// one.
type logLine struct {
	TS        string `json:"ts"`
	Stream    string `json:"stream"`
	TaskID    string `json:"task_id"`
	Pod       string `json:"pod"`
	Container string `json:"container"`
	Text      string `json:"text"`
	Partial   bool   `json:"partial"`
}

func logsCommand() *command {
	var (
		follow, timestamps, tasks, download, previous bool
		tail                                          int
		since, until, namespace, container            string
		streams                                       stringList
	)
	return &command{
		name: "logs", args: "<service|pod/name|kind/name>", nargs: 1,
		summary: "Print a service's or a pod's logs, and follow them with --follow",
		ops:     []string{"stream-service-logs", "download-service-logs", "stream-pod-logs", "download-pod-logs", "stream-workload-logs"},
		doc: `What the service wrote to stderr goes to stderr. With --output json, each
line is a batch of lines, as the API streams them.

In a Kubernetes project, pod/<pod> prints a pod's container's logs, -c naming
the container of a pod of several, and deployment/<name>, statefulset/,
daemonset/, replicaset/, job/ or cronjob/ every pod's of the workload, each
line after its <pod>/<container>, with the pods that start too with --follow;
an init container's only when -c names it.
Both need --namespace. Kubernetes keeps a container's stdout and stderr as one
log, which goes to stdout.`,
		flags: func(fs *flag.FlagSet) {
			fs.BoolVar(&follow, "follow", false, "print the new lines too, until Ctrl-C")
			fs.IntVar(&tail, "tail", 200, "start with this `number` of each task's or container's latest lines")
			fs.StringVar(&since, "since", "", "only the lines from this `time`, in RFC 3339, or this long ago, such as 1h")
			fs.StringVar(&until, "until", "", "only the lines until this `time`, as --since: with --tail, the latest before it")
			fs.Var(&streams, "stream", "only `stdout` or stderr")
			fs.BoolVar(&timestamps, "timestamps", false, "start each line with its time")
			fs.BoolVar(&tasks, "tasks", false, "start each line with its task's ID")
			fs.BoolVar(&download, "download", false, "print every line that the cluster has, as <time> <stream> <task> <text>, or a pod's as <pod>/<container> <text>")
			fs.BoolVar(&previous, "previous", false, "print a pod's previous container's logs, as after a crash")
			kubeFlags(fs, &namespace, &container)
		},
		run: func(ctx context.Context, a *app, in call) error {
			kind, name, isKube, err := kubeTarget(in.args[0])
			if err != nil {
				return err
			}
			if isKube {
				k := kubeLogs{kind: kind, name: name, namespace: namespace, container: container, since: since,
					tail: tail, follow: follow, timestamps: timestamps, previous: previous, download: download,
					tailSet: in.set["tail"]}
				if until != "" || len(streams) > 0 || tasks {
					return usagef("a pod's logs have no --until, --stream or --tasks")
				}
				return k.run(ctx, a)
			}
			if namespace != "" || container != "" || previous {
				return usagef("--namespace, --container and --previous are a pod's or a workload's: name it pod/<pod> or <kind>/<name>")
			}
			if download && (follow || timestamps || tasks) {
				return usagef("--download has no --follow, --timestamps or --tasks")
			}
			id, err := a.resolve(ctx, "service", in.args[0])
			if err != nil {
				return err
			}
			project, err := a.projectID(ctx)
			if err != nil {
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
			r := client.Request{Op: api.ByID("stream-service-logs"), Params: map[string]string{"project_id": project, "service_id": id}, Query: q}
			if download {
				if in.set["tail"] {
					q.Set("tail", strconv.Itoa(tail))
				}
				r.Op = api.ByID("download-service-logs")
				return c.Copy(ctx, r, a.Stdout)
			}
			q.Set("tail", strconv.Itoa(tail))
			q.Set("follow", strconv.FormatBool(follow))
			p := &logPrinter{a: a, timestamps: timestamps, tasks: tasks}
			return c.Stream(ctx, r, p.event)
		},
	}
}

// kubeLogs are a Kubernetes pod's or workload's logs, as labctl logs asks
// for them (K8S-08).
type kubeLogs struct {
	kind, name, namespace, container, since string
	tail                                    int
	follow, timestamps, previous, download  bool
	tailSet                                 bool
}

func (k kubeLogs) run(ctx context.Context, a *app) error {
	pod := k.kind == "pod"
	switch {
	case k.namespace == "":
		return usagef("%s/%s needs --namespace", k.kind, k.name)
	case k.previous && !pod:
		return usagef("--previous is a pod's: pod/<pod>")
	case k.download && !pod:
		return usagef("--download is a pod's: a workload's latest lines print without --follow")
	case k.download && k.follow:
		return usagef("--download has no --follow")
	}
	project, err := a.projectID(ctx)
	if err != nil {
		return err
	}
	c, err := a.api()
	if err != nil {
		return err
	}
	q := url.Values{}
	if k.container != "" {
		q.Set("container", k.container)
	}
	if k.since != "" {
		q.Set("since", k.since)
	}
	if k.previous {
		q.Set("previous", "true")
	}
	params := map[string]string{"project_id": project, "namespace": k.namespace}
	r := client.Request{Params: params, Query: q}
	if pod {
		params["pod"] = k.name
		r.Op = api.ByID("stream-pod-logs")
	} else {
		params["kind"], params["name"] = k.kind, k.name
		r.Op = api.ByID("stream-workload-logs")
	}
	if k.download {
		if k.tailSet {
			q.Set("tail", strconv.Itoa(k.tail))
		}
		if k.timestamps {
			q.Set("timestamps", "true")
		}
		r.Op = api.ByID("download-pod-logs")
		return c.Copy(ctx, r, a.Stdout)
	}
	q.Set("tail", strconv.Itoa(k.tail))
	q.Set("follow", strconv.FormatBool(k.follow))
	p := &logPrinter{a: a, timestamps: k.timestamps, pods: !pod}
	return c.Stream(ctx, r, p.event)
}

// logPrinter prints the events of a service's or a pod's logs.
type logPrinter struct {
	a                 *app
	timestamps, tasks bool
	// pods starts each line with its <pod>/<container>, as a workload's
	// logs do.
	pods bool
	// last are the lines of the latest time, lastTS, and how often each
	// came. A stream that resumes may send them again: skip are those that
	// it may still send.
	last, skip map[logLine]int
	lastTS     string
	// partial are the tasks' streams whose line isn't complete.
	partial map[string]bool
}

func (p *logPrinter) event(e client.Event) error {
	switch e.Name {
	case client.Resumed:
		p.skip = maps.Clone(p.last)
	case "lines":
		if p.a.opts.output != "table" {
			_, err := p.a.printJSON(e.Data)
			return err
		}
		var d struct {
			Lines []logLine `json:"lines"`
		}
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return err
		}
		for _, l := range d.Lines {
			if err := p.line(l); err != nil {
				return err
			}
		}
	case "warning":
		// A part of the logs that the stream doesn't have (LOG-03): on
		// stderr, so that stdout holds only the logs, in every format.
		var d struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return err
		}
		_, err := fmt.Fprintf(p.a.Stderr, "warning: %s\n", d.Message)
		return err
	case "end":
		var d struct {
			Reason string `json:"reason"`
			Error  *struct{ Code, Message string }
		}
		if err := json.Unmarshal(e.Data, &d); err != nil {
			return err
		}
		switch {
		case d.Error != nil:
			return fmt.Errorf("the logs stopped: %s: %s", d.Error.Code, d.Error.Message)
		case d.Reason == "max_duration":
			return fmt.Errorf("the logs stopped: a stream lasts 4 hours at most. Run the command again, with --since %s", p.lastTS)
		}
		return client.ErrStop
	}
	return nil
}

// line prints a line, unless a stream that resumed sends it again.
func (p *logPrinter) line(l logLine) error {
	if l.TS == p.lastTS && p.skip[l] > 0 {
		p.skip[l]--
		return nil
	}
	if l.TS != p.lastTS {
		p.lastTS, p.last = l.TS, map[logLine]int{}
	}
	p.last[l]++
	key := l.TaskID + " " + l.Pod + " " + l.Container + " " + l.Stream
	start := !p.partial[key]
	if p.partial == nil {
		p.partial = map[string]bool{}
	}
	p.partial[key] = l.Partial
	text := l.Text
	if start && p.tasks {
		text = l.TaskID + " " + text
	}
	if start && p.pods {
		text = l.Pod + "/" + l.Container + " " + text
	}
	if start && p.timestamps {
		text = l.TS + " " + text
	}
	if !l.Partial {
		text += "\n"
	}
	w := p.a.Stdout
	if l.Stream == "stderr" {
		w = p.a.Stderr
	}
	_, err := io.WriteString(w, text)
	return err
}
