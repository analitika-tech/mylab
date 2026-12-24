package mail

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"text/template"

	"github.com/analitika-tech/myLab/internal/platform/secret"
)

// templateFiles are the templates: one for each kind, named <kind>.txt. A
// template's first line is "Subject: " and the subject, then comes a blank
// line, and the rest is the body. Both are text/template templates.
//
//go:embed templates/*.txt
var templateFiles embed.FS

// FrontendURLField is the field of every template's data that the Renderer
// sets: MYLAB_FRONTEND_URL, without a trailing slash, such as
// https://lab.example.com. Links are made of it, such as
// {{.FrontendURL}}/sign-in.
const FrontendURLField = "FrontendURL"

// Data is the data that a template renders: the values of its fields, such
// as {{.Link}}. A secret.Value renders as what it holds.
type Data map[string]any

// Renderer renders messages from the embedded templates. A template that
// uses a field that the data lacks fails to render.
type Renderer struct {
	frontendURL string
	templates   map[Kind]*parsed
}

// parsed is a parsed template.
type parsed struct {
	subject, body *template.Template
}

// NewRenderer returns a Renderer that renders links to the frontend at
// frontendURL. It fails when a template is malformed.
func NewRenderer(frontendURL string) (*Renderer, error) {
	names, err := fs.Glob(templateFiles, "templates/*.txt")
	if err != nil {
		return nil, err
	}
	r := &Renderer{frontendURL: strings.TrimSuffix(frontendURL, "/"), templates: make(map[Kind]*parsed, len(names))}
	for _, name := range names {
		kind := Kind(strings.TrimSuffix(path.Base(name), ".txt"))
		if !kind.valid() {
			return nil, fmt.Errorf("mail: the template %s: its name isn't a kind", name)
		}
		src, err := templateFiles.ReadFile(name)
		if err != nil {
			return nil, err
		}
		if r.templates[kind], err = parse(kind, string(src)); err != nil {
			return nil, fmt.Errorf("mail: the template %s: %w", name, err)
		}
	}
	return r, nil
}

// parse parses the template of the kind, whose source is src.
func parse(kind Kind, src string) (*parsed, error) {
	head, body, ok := strings.Cut(src, "\n\n")
	subject, isSubject := strings.CutPrefix(head, "Subject: ")
	if !ok || !isSubject || strings.Contains(subject, "\n") {
		return nil, errors.New(`want a first line of "Subject: " and the subject, a blank line, and the body`)
	}
	p := &parsed{}
	var err error
	if p.subject, err = template.New(string(kind) + " subject").Option("missingkey=error").Parse(subject); err != nil {
		return nil, err
	}
	if p.body, err = template.New(string(kind)).Option("missingkey=error").Parse(body); err != nil {
		return nil, err
	}
	return p, nil
}

// Render renders the message of the kind to the address to, with data and
// the frontend's URL. It fails when there's no such template, when the
// template uses a field that data lacks, when data sets FrontendURL, or
// when the message can't be sent, such as when its subject isn't one line.
func (r *Renderer) Render(kind Kind, to string, data Data) (Message, error) {
	t, ok := r.templates[kind]
	if !ok {
		return Message{}, fmt.Errorf("mail: there's no template %q", kind)
	}
	if _, ok := data[FrontendURLField]; ok {
		return Message{}, fmt.Errorf("mail: the data of the template %q sets %s, which the renderer sets", kind, FrontendURLField)
	}
	fields := make(map[string]any, len(data)+1)
	for k, v := range data {
		if s, ok := v.(secret.Value); ok {
			v = revealed{s}
		}
		fields[k] = v
	}
	fields[FrontendURLField] = r.frontendURL

	var subject strings.Builder
	if err := t.subject.Execute(&subject, fields); err != nil {
		return Message{}, fmt.Errorf("mail: rendering the template %q: %w", kind, err)
	}
	var body bytes.Buffer
	// Room for the whole of a usual message, so that the buffer doesn't
	// grow, which would leave copies of the text that Wipe can't reach.
	body.Grow(4 << 10)
	if err := t.body.Execute(&body, fields); err != nil {
		clear(body.Bytes())
		return Message{}, fmt.Errorf("mail: rendering the template %q: %w", kind, err)
	}
	m := Message{Kind: kind, To: to, Subject: subject.String(), Text: secret.New(body.Bytes())}
	if err := m.check(); err != nil {
		m.Text.Wipe()
		return Message{}, err
	}
	return m, nil
}

// revealed is a secret.Value that a template renders as what it holds.
type revealed struct{ v secret.Value }

// Format writes what r holds, whatever the verb.
func (r revealed) Format(f fmt.State, _ rune) {
	_, _ = f.Write(r.v.Reveal())
}
