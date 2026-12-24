// <code-editor> turns the textarea inside it into a code editor: CodeMirror
// 6, which vendor.sh bundles into vendor/codemirror.js, in YAML mode, with
// line numbers, search, and Tab that inserts spaces. The page renders the
// textarea, so without this script the form works as it is. With it, the
// textarea is hidden, and the editor writes its text back to the textarea as
// it changes, and before the form posts, so the form posts what the editor
// shows, as it would the textarea's. A read-only textarea gets a read-only
// editor.
//
// Its kind attribute names the kind of document, such as playbook or
// compose: each kind has its own schema, whose keys the editor completes,
// and each editor its own document, named by a URI of its kind (data-uri),
// so no kind shares another's schema. Its document attribute names the
// document within its kind, such as a playbook's ID, or new.
//
// Its problems attribute names, by its id, the element that lists the
// errors and the warnings that the page shows about the document: each is a
// link with data-line, data-column, data-severity and data-message, and the
// editor shows each as a lint marker at its line and column, which count
// characters from 1, a tab as one. Clicking one moves the cursor there,
// rather than to the textarea, the link's own target.
//
// Its colors are the design system's tokens, from app.css, in both themes.
// docs/GUIDE.md describes it.
import {
  EditorSelection,
  EditorState,
  EditorView,
  autocompletion,
  bracketMatching,
  classHighlighter,
  completionKeymap,
  defaultKeymap,
  drawSelection,
  highlightActiveLine,
  highlightActiveLineGutter,
  highlightSelectionMatches,
  highlightSpecialChars,
  history,
  historyKeymap,
  indentOnInput,
  indentUnit,
  indentWithTab,
  keymap,
  lineNumbers,
  lintGutter,
  lintKeymap,
  search,
  searchKeymap,
  setDiagnostics,
  syntaxHighlighting,
  yaml,
} from "./vendor/codemirror.js";

// playbookSchema is the schema of an Ansible playbook, as the master takes
// one: the keys of a play, on a line indented by 2 at most, after its "- ",
// and those of a task, below. It leaves out what the master refuses, such as
// vars_files, include_tasks and local_action.
const playbookSchema = {
  levels: [
    {
      maxIndent: 2,
      keys: [
        "any_errors_fatal", "become", "become_method", "become_user", "check_mode", "collections", "diff",
        "environment", "gather_facts", "handlers", "hosts", "ignore_errors", "ignore_unreachable",
        "max_fail_percentage", "module_defaults", "name", "order", "post_tasks", "pre_tasks", "roles", "serial",
        "strategy", "tags", "tasks", "throttle", "timeout", "vars",
      ],
    },
    {
      keys: [
        "always", "args", "become", "become_method", "become_user", "block", "changed_when", "check_mode", "delay",
        "diff", "environment", "failed_when", "ignore_errors", "listen", "loop", "loop_control", "name", "no_log",
        "notify", "register", "rescue", "retries", "run_once", "tags", "throttle", "timeout", "until", "vars", "when",
        "ansible.builtin.apt", "ansible.builtin.command", "ansible.builtin.copy", "ansible.builtin.debug",
        "ansible.builtin.file", "ansible.builtin.get_url", "ansible.builtin.lineinfile", "ansible.builtin.package",
        "ansible.builtin.ping", "ansible.builtin.service", "ansible.builtin.set_fact", "ansible.builtin.shell",
        "ansible.builtin.systemd_service", "ansible.builtin.template", "ansible.builtin.user",
        "ansible.builtin.wait_for", "community.docker.docker_swarm",
      ],
    },
  ],
};

// composeSchema is the schema of a Compose file, as the master takes one
// for a Swarm stack: the top level's keys; then, at an indentation of 2,
// the names of services, networks, volumes, configs and secrets, which it
// doesn't complete; at 4, the keys of a service, a config, a secret, a
// network or a volume; and deeper, those of deploy, healthcheck, ports,
// volumes, logging, and a service's configs and secrets. It leaves out
// what the master refuses, such as build, env_file and file.
const composeSchema = {
  levels: [
    { maxIndent: 0, keys: ["configs", "networks", "secrets", "services", "volumes"] },
    { maxIndent: 2, keys: [] },
    {
      maxIndent: 4,
      keys: [
        "cap_add", "cap_drop", "command", "configs", "deploy", "dns", "entrypoint", "environment", "extra_hosts",
        "healthcheck", "hostname", "image", "init", "labels", "logging", "networks", "ports", "read_only", "secrets",
        "stop_grace_period", "stop_signal", "sysctls", "tmpfs", "ulimits", "user", "volumes", "working_dir",
        "attachable", "content", "driver", "driver_opts", "external", "internal", "ipam", "name", "template_driver",
      ],
    },
    {
      keys: [
        "condition", "constraints", "cpus", "delay", "disable", "endpoint_mode", "failure_action", "gid", "interval",
        "labels", "limits", "max_attempts", "max_failure_ratio", "max_replicas_per_node", "memory", "mode", "monitor",
        "options", "order", "parallelism", "placement", "preferences", "protocol", "published", "read_only",
        "replicas", "reservations", "resources", "restart_policy", "retries", "rollback_config", "source",
        "start_period", "target", "test", "timeout", "type", "uid", "update_config", "window",
      ],
    },
  ],
};

// theme is the editor's look: a field's, with the design system's tokens
// (app.css), whose values follow the page's theme, light or dark. A theme
// takes precedence over CodeMirror's base themes. The lint markers are drawn
// with CSS: the base themes draw them as data: URL images, which the
// Content-Security-Policy refuses.
const theme = EditorView.theme({
  "&": {
    color: "var(--color-fg)",
    backgroundColor: "var(--color-field)",
    borderBottom: "1px solid var(--color-line-strong)",
    minHeight: "10rem",
    maxHeight: "40rem",
    fontSize: "0.875rem",
  },
  "&.cm-focused": { outline: "2px solid var(--color-accent)", outlineOffset: "-2px" },
  ".cm-scroller": { fontFamily: "var(--font-mono)", lineHeight: "1.25rem", letterSpacing: "0.02rem" },
  ".cm-content": { caretColor: "var(--color-fg)", padding: "0.6875rem 0" },
  ".cm-cursor, .cm-dropCursor": { borderLeftColor: "var(--color-fg)" },
  "&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection":
    { backgroundColor: "var(--color-line)" },
  ".cm-gutters": {
    color: "var(--color-muted)",
    backgroundColor: "var(--color-surface)",
    borderRight: "1px solid var(--color-line)",
  },
  ".cm-activeLine": { backgroundColor: "var(--color-hover)" },
  ".cm-activeLineGutter": { color: "var(--color-fg)", backgroundColor: "var(--color-hover)" },
  ".cm-selectionMatch": { backgroundColor: "var(--color-hover)", outline: "1px solid var(--color-line-strong)" },
  "&.cm-focused .cm-matchingBracket, .cm-matchingBracket": {
    backgroundColor: "transparent",
    outline: "1px solid var(--color-accent)",
  },
  "&.cm-focused .cm-nonmatchingBracket, .cm-nonmatchingBracket": { color: "var(--color-danger)" },
  ".cm-searchMatch": { backgroundColor: "transparent", outline: "1px solid var(--color-warning)" },
  ".cm-searchMatch.cm-searchMatch-selected": { backgroundColor: "var(--color-line)" },
  ".cm-panels": { color: "var(--color-fg)", backgroundColor: "var(--color-surface)" },
  ".cm-panels.cm-panels-top": { borderBottom: "1px solid var(--color-line)" },
  ".cm-textfield": {
    color: "var(--color-fg)",
    backgroundColor: "var(--color-field)",
    border: "none",
    borderBottom: "1px solid var(--color-line-strong)",
  },
  ".cm-button": {
    color: "var(--color-white)",
    backgroundColor: "var(--color-button-secondary)",
    backgroundImage: "none",
    border: "none",
  },
  ".cm-tooltip": {
    color: "var(--color-fg)",
    backgroundColor: "var(--color-surface)",
    border: "1px solid var(--color-line)",
  },
  ".cm-tooltip-autocomplete > ul > li[aria-selected]": { color: "var(--color-fg)", backgroundColor: "var(--color-hover)" },
  ".cm-diagnostic-error": { borderLeftColor: "var(--color-danger)" },
  ".cm-diagnostic-warning": { borderLeftColor: "var(--color-warning)" },
  ".cm-lintRange-error": { backgroundImage: "none", textDecoration: "underline wavy var(--color-danger)" },
  ".cm-lintRange-warning": { backgroundImage: "none", textDecoration: "underline wavy var(--color-warning)" },
  ".cm-lint-marker": { content: "normal", width: "0.5rem", height: "0.5rem", margin: "0.375rem auto", borderRadius: "50%" },
  ".cm-lint-marker-error": { backgroundColor: "var(--color-danger)" },
  ".cm-lint-marker-warning": { backgroundColor: "var(--color-warning)" },
  // The syntax's colors, by the classes of classHighlighter.
  ".tok-propertyName": { color: "var(--color-accent)" },
  ".tok-string, .tok-string2, .tok-literal": { color: "var(--color-success)" },
  ".tok-number, .tok-bool, .tok-atom": { color: "var(--color-warning)" },
  ".tok-keyword, .tok-meta, .tok-labelName, .tok-typeName": { color: "var(--color-info)" },
  ".tok-comment": { color: "var(--color-muted)", fontStyle: "italic" },
  ".tok-punctuation, .tok-operator": { color: "var(--color-muted)" },
  ".tok-invalid": { color: "var(--color-danger)" },
});

// kinds are the kinds of documents, by the kind attribute: each one's
// schema, and the URI of one of its documents, by its name.
const kinds = {
  playbook: { schema: playbookSchema, uri: (name) => `mylab:playbook/${name}.yaml` },
  compose: { schema: composeSchema, uri: (name) => `mylab:compose/${name}.yaml` },
};

// keyCompletion returns the completion of the keys of schema: at a key that
// a line starts, after its indentation and a list item's "- ", the keys of
// the level of that indentation. It completes as the user types a key, or
// at Ctrl-Space anywhere a key may start.
function keyCompletion(schema) {
  return (context) => {
    const line = context.state.doc.lineAt(context.pos);
    const match = /^(\s*)(-\s+)?([\w.]*)$/.exec(line.text.slice(0, context.pos - line.from));
    if (!match || (!context.explicit && match[3] === "")) {
      return null;
    }
    const indent = match[1].length + (match[2]?.length ?? 0);
    const level = schema.levels.find((l) => l.maxIndent === undefined || indent <= l.maxIndent);
    if (level.keys.length === 0) {
      return null;
    }
    return {
      from: context.pos - match[3].length,
      options: level.keys.map((key) => ({ label: key, type: "property", apply: `${key}: ` })),
      validFor: /^[\w.]*$/,
    };
  };
}

// positionOf returns the offset in doc of line and column, which count from
// 1, and count characters, a tab as one, as the API does: code points, which
// may be two of JavaScript's UTF-16 units. A position past the end of its
// line, or of the document, is its end.
function positionOf(doc, line, column) {
  const l = doc.line(Math.min(Math.max(line, 1), doc.lines));
  let offset = 0;
  let n = 1;
  for (const ch of l.text) {
    if (n >= column) {
      break;
    }
    offset += ch.length;
    n++;
  }
  return l.from + offset;
}

// tokenEnd returns the end of the token at from, in its line: up to the
// white space, colon, comma or bracket that ends it, or one character, so
// that a marker always covers something it can underline.
function tokenEnd(doc, from) {
  const line = doc.lineAt(from);
  const rest = line.text.slice(from - line.from);
  const token = /^[^\s:,[\]{}]+/.exec(rest);
  if (token) {
    return from + token[0].length;
  }
  return Math.min(from + 1, line.to);
}

class CodeEditor extends HTMLElement {
  // #view is the editor; #textarea the textarea that it stands for; and
  // #timer writes the editor's text back to it, a moment after a change.
  #view = null;
  #textarea = null;
  #timer = 0;

  connectedCallback() {
    if (this.#view) {
      return;
    }
    const textarea = this.querySelector("textarea");
    if (!textarea) {
      return;
    }
    this.#textarea = textarea;
    const kind = kinds[this.getAttribute("kind") ?? ""];
    if (kind) {
      this.dataset.uri = kind.uri(this.getAttribute("document") || "new");
    }
    const extensions = [
      lineNumbers(),
      highlightActiveLineGutter(),
      highlightSpecialChars(),
      history(),
      drawSelection(),
      indentOnInput(),
      bracketMatching(),
      highlightActiveLine(),
      highlightSelectionMatches(),
      search({ top: true }),
      lintGutter(),
      syntaxHighlighting(classHighlighter),
      theme,
      yaml(),
      EditorState.tabSize.of(2),
      indentUnit.of("  "),
      keymap.of([
        ...defaultKeymap,
        ...historyKeymap,
        ...searchKeymap,
        ...lintKeymap,
        ...completionKeymap,
        indentWithTab,
      ]),
      EditorView.contentAttributes.of(this.#contentAttributes(textarea)),
      EditorView.updateListener.of((update) => {
        if (update.docChanged) {
          this.#writeSoon();
        }
      }),
    ];
    if (kind) {
      extensions.push(autocompletion({ override: [keyCompletion(kind.schema)] }));
    }
    if (textarea.readOnly) {
      extensions.push(EditorState.readOnly.of(true));
    }
    this.#view = new EditorView({
      state: EditorState.create({ doc: textarea.value, extensions }),
    });
    textarea.after(this.#view.dom);
    textarea.hidden = true;
    textarea.form?.addEventListener("submit", this.#write, true);
    this.#label()?.addEventListener("click", this.#focus);
    this.#problems()?.addEventListener("click", this.#jump);
    this.#showProblems();
  }

  disconnectedCallback() {
    this.#textarea?.form?.removeEventListener("submit", this.#write, true);
    this.#label()?.removeEventListener("click", this.#focus);
    this.#problems()?.removeEventListener("click", this.#jump);
    clearTimeout(this.#timer);
  }

  // #contentAttributes are the attributes of the editor's content, which
  // screen readers read as the field: the textarea's label, its hint or
  // error, and whether it's invalid.
  #contentAttributes(textarea) {
    const attrs = { "aria-label": this.#label()?.textContent.trim() ?? "", spellcheck: "false" };
    for (const name of ["aria-describedby", "aria-invalid"]) {
      const value = textarea.getAttribute(name);
      if (value) {
        attrs[name] = value;
      }
    }
    return attrs;
  }

  // #label returns the textarea's label, which focuses the editor.
  #label() {
    if (!this.#textarea?.id) {
      return null;
    }
    return document.querySelector(`label[for="${CSS.escape(this.#textarea.id)}"]`);
  }

  // #problems returns the element that lists the problems, or null.
  #problems() {
    const id = this.getAttribute("problems");
    return id ? document.getElementById(id) : null;
  }

  #focus = () => {
    this.#view?.focus();
  };

  // #write writes the editor's text back to the textarea, at once.
  #write = () => {
    clearTimeout(this.#timer);
    if (this.#view && this.#textarea) {
      this.#textarea.value = this.#view.state.doc.toString();
    }
  };

  // #writeSoon writes the editor's text back to the textarea once the user
  // pauses, so that a long document isn't copied at each keystroke.
  #writeSoon() {
    clearTimeout(this.#timer);
    this.#timer = setTimeout(this.#write, 250);
  }

  // #showProblems shows the problems that the page lists as lint markers.
  #showProblems() {
    const list = this.#problems();
    if (!list || !this.#view) {
      return;
    }
    const doc = this.#view.state.doc;
    const diagnostics = [];
    for (const link of list.querySelectorAll("a[data-line][data-column]")) {
      const from = positionOf(doc, Number(link.dataset.line), Number(link.dataset.column));
      diagnostics.push({
        from,
        to: tokenEnd(doc, from),
        severity: link.dataset.severity === "warning" ? "warning" : "error",
        message: link.dataset.message ?? "",
      });
    }
    this.#view.dispatch(setDiagnostics(this.#view.state, diagnostics));
  }

  // #jump moves the cursor to the problem whose link was clicked, and
  // focuses the editor.
  #jump = (event) => {
    const link = event.target.closest?.("a[data-line][data-column]");
    if (!link || !this.#view) {
      return;
    }
    event.preventDefault();
    const pos = positionOf(this.#view.state.doc, Number(link.dataset.line), Number(link.dataset.column));
    this.#view.dispatch({
      selection: EditorSelection.cursor(pos),
      effects: EditorView.scrollIntoView(pos, { y: "center" }),
    });
    this.#view.dom.scrollIntoView({ block: "nearest" });
    this.#view.focus();
  };
}

customElements.define("code-editor", CodeEditor);
