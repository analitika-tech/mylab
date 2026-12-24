// <server-command> runs a command on a project's servers (UI-39) from the
// form inside it, [data-command], and shows each server's output and
// result as they come.
//
// Run posts the form to its action, one of the UI's routes, accepting a
// stream of server-sent events, which the route relays from the API's
// command in process, with the session's token: the browser never holds
// one. Each event's data is an HTML fragment that templ rendered:
// exec-started, the command's servers, which go in [data-results], and
// show the output's section, [data-output]; exec-output, a line, which
// goes at the end of [data-lines], whose <log-viewer> keeps the latest
// lines and follows the end; exec-result, a server's row, which replaces
// the one with its data-server-row; exec-ended, the servers with their
// results, and how the command ended; exec-refused, the API's refusal to
// run it, which goes in [data-refused]; and ended, a session that's over,
// which loads the page again, and so goes to sign in.
//
// A command as root on more than one server asks first, in the element's
// <dialog>, which names the servers and shows the command. Stop, and
// leaving the page, which asks first while a command runs, end the
// stream, which ends the command on each server where it still runs; the
// script then gets the command's record, its data-results-path, until it
// ended, and shows each server's result. All checks, or unchecks, every
// server, and [data-filter] shows one server's lines. The status,
// [data-status], which screen readers announce, says where the command
// is, with the texts of the element's data-running, data-stopping,
// data-stopped, data-lost and data-failed attributes. Its rendered text
// says that the page needs its script, which clears it. docs/GUIDE.md
// describes it.

// pollEvery and pollTries are how often, and how many times, the script
// gets a stopped command's record until it ended: the master ends each
// server's command within 2 seconds of its stream's end.
const pollEvery = 1000;
const pollTries = 15;

class ServerCommand extends HTMLElement {
  #form = null;
  #run = null;
  #stop = null;
  #status = null;
  #refused = null;
  #output = null;
  #results = null;
  #lines = null;
  #filter = null;
  #dialog = null;
  // #controller aborts the running command's request, and is null while
  // none runs; #stopped says that Stop ended it; #ended that its stream
  // is over.
  #controller = null;
  #stopped = false;
  #ended = false;

  connectedCallback() {
    if (this.#form) {
      return;
    }
    this.#form = this.querySelector("form[data-command]");
    if (!this.#form) {
      return;
    }
    this.#run = this.#form.querySelector("button[data-run]");
    this.#stop = this.#form.querySelector("button[data-stop]");
    this.#status = this.#form.querySelector("[data-status]");
    this.#refused = this.querySelector("[data-refused]");
    this.#output = this.querySelector("[data-output]");
    this.#results = this.querySelector("[data-results]");
    this.#lines = this.querySelector("[data-lines]");
    this.#filter = this.querySelector("select[data-filter]");
    this.#dialog = this.querySelector("dialog[data-confirm]");
    this.#say("");

    this.#form.addEventListener("submit", this.#submit);
    this.#form.addEventListener("change", this.#changed);
    this.#stop?.addEventListener("click", this.#stopClicked);
    this.#filter?.addEventListener("change", this.#filtered);
    this.#dialog?.addEventListener("close", this.#confirmed);
    window.addEventListener("beforeunload", this.#leaving);
    window.addEventListener("pagehide", this.#hidden);
    window.addEventListener("pageshow", this.#restored);
  }

  disconnectedCallback() {
    window.removeEventListener("beforeunload", this.#leaving);
    window.removeEventListener("pagehide", this.#hidden);
    window.removeEventListener("pageshow", this.#restored);
    this.#controller?.abort();
  }

  get #running() {
    return this.#controller !== null;
  }

  // #say puts message in the status, which screen readers announce.
  #say(message) {
    if (this.#status) {
      this.#status.textContent = message ?? "";
    }
  }

  // #boxes are the servers' checkboxes, and #all is All's.
  #boxes() {
    return [...this.#form.querySelectorAll('input[type="checkbox"][name="server_id"]')];
  }

  #all() {
    return this.#form.querySelector('input[type="checkbox"][name="all"]');
  }

  // #changed keeps All and the servers in step: All checks, or unchecks,
  // every server, and All is checked while every server is.
  #changed = (event) => {
    const all = this.#all();
    const boxes = this.#boxes();
    if (!all) {
      return;
    }
    if (event.target === all) {
      for (const box of boxes) {
        box.checked = all.checked;
      }
    } else if (event.target.name === "server_id") {
      all.checked = boxes.length > 0 && boxes.every((box) => box.checked);
    }
  };

  // #targets returns the names of the servers that the command runs on,
  // as their labels say, or null when All is checked and the page doesn't
  // list the servers.
  #targets() {
    const all = this.#all()?.checked;
    const boxes = this.#boxes();
    if (all && boxes.length === 0) {
      return null;
    }
    return boxes
      .filter((box) => all || box.checked)
      .map((box) => this.#form.querySelector(`label[for="${CSS.escape(box.id)}"]`)?.textContent.trim() || box.value);
  }

  // #submit runs the command, after the dialog's confirmation for one as
  // root on more than one server.
  #submit = (event) => {
    event.preventDefault();
    if (this.#running) {
      return;
    }
    const root = this.#form.elements.namedItem("root");
    const asRoot = root instanceof HTMLInputElement && root.checked && !root.disabled;
    const targets = this.#targets();
    if (asRoot && this.#dialog && (targets === null || targets.length > 1)) {
      this.#ask(targets);
      return;
    }
    this.#start();
  };

  // #ask opens the dialog, with the servers and the command.
  #ask(targets) {
    const list = this.#dialog.querySelector("[data-confirm-servers]");
    const command = this.#dialog.querySelector("[data-confirm-command]");
    list.replaceChildren(
      ...(targets ?? [this.dataset.every || "Every server of the project"]).map((name) => {
        const li = document.createElement("li");
        li.textContent = name;
        return li;
      }),
    );
    command.textContent = this.#form.elements.namedItem("command")?.value ?? "";
    this.#dialog.returnValue = "";
    this.#dialog.showModal();
  }

  // #confirmed runs the command once the dialog closed with Run as root,
  // and otherwise gives the focus back to Run.
  #confirmed = () => {
    if (this.#dialog.returnValue === "run") {
      this.#start();
    } else {
      this.#run?.focus();
    }
  };

  // #busy shows that a command runs: Run says so, and Stop shows; or that
  // none does.
  #busy(on) {
    if (this.#run) {
      if (on) {
        this.#run.setAttribute("aria-disabled", "true");
        this.#run.textContent = this.dataset.running || "Running…";
      } else {
        this.#run.removeAttribute("aria-disabled");
        this.#run.textContent = "Run";
      }
    }
    if (this.#stop) {
      this.#stop.hidden = !on;
    }
  }

  // #start posts the form, and reads the stream that answers it.
  async #start() {
    const body = new URLSearchParams(new FormData(this.#form));
    const controller = new AbortController();
    this.#controller = controller;
    this.#stopped = false;
    this.#ended = false;
    this.#refused?.replaceChildren();
    this.#results?.replaceChildren();
    this.#lines?.replaceChildren();
    if (this.#filter) {
      this.#filter.replaceChildren(this.#filter.options[0]);
      this.#filter.value = "";
    }
    this.#busy(true);
    this.#say(this.dataset.running);
    let response;
    try {
      response = await fetch(this.#form.action, {
        method: "POST",
        body,
        headers: { Accept: "text/event-stream" },
        credentials: "same-origin",
        cache: "no-store",
        signal: controller.signal,
      });
    } catch {
      this.#done(controller, this.#stopped ? this.dataset.stopped : this.dataset.lost);
      return;
    }
    const type = response.headers.get("Content-Type") || "";
    if (!response.ok || !type.startsWith("text/event-stream")) {
      // A session that ended sends the browser to sign in.
      if (response.redirected) {
        window.location.assign(response.url);
        return;
      }
      this.#done(controller, `${this.dataset.failed} ${response.status}.`);
      return;
    }
    try {
      await this.#read(response.body);
    } catch {
      // Stop, leaving the page, or a lost connection, below.
    }
    if (this.#controller !== controller) {
      return;
    }
    if (this.#ended) {
      this.#done(controller);
      return;
    }
    // The stream is over, so leaving the page ends nothing more; Run waits
    // for the command's record to say each server's end.
    this.#ended = true;
    if (this.#stop) {
      this.#stop.hidden = true;
    }
    this.#say(this.#stopped ? this.dataset.stopping : this.dataset.lost);
    await this.#poll(controller);
  }

  // #read reads the stream of server-sent events in body, and handles each
  // event, until it ends.
  async #read(body) {
    const reader = body.pipeThrough(new TextDecoderStream()).getReader();
    let buffer = "";
    for (;;) {
      const { value, done } = await reader.read();
      if (done) {
        return;
      }
      buffer += value.replace(/\r\n?/g, "\n");
      let end;
      while ((end = buffer.indexOf("\n\n")) >= 0) {
        const block = buffer.slice(0, end);
        buffer = buffer.slice(end + 2);
        let name = "message";
        const data = [];
        for (const line of block.split("\n")) {
          if (line.startsWith(":")) {
            continue;
          }
          const colon = line.indexOf(":");
          const field = colon < 0 ? line : line.slice(0, colon);
          let text = colon < 0 ? "" : line.slice(colon + 1);
          if (text.startsWith(" ")) {
            text = text.slice(1);
          }
          if (field === "event") {
            name = text;
          } else if (field === "data") {
            data.push(text);
          }
        }
        if (data.length > 0) {
          this.#handle(name, data.join("\n"));
        }
      }
    }
  }

  // #fragment returns the nodes of html, a fragment that templ rendered.
  #fragment(html) {
    const template = document.createElement("template");
    template.innerHTML = html;
    return template.content;
  }

  // #handle puts an event's fragment in its place.
  #handle(name, data) {
    switch (name) {
      case "exec-refused":
        this.#refused?.replaceChildren(this.#fragment(data));
        this.#say("");
        this.#ended = true;
        break;
      case "exec-started":
        this.#results?.replaceChildren(this.#fragment(data));
        this.#fillFilter();
        if (this.#output) {
          this.#output.hidden = false;
        }
        break;
      case "exec-output": {
        const line = this.#fragment(data).firstElementChild;
        if (line && this.#lines) {
          const shown = this.#filter?.value ?? "";
          line.hidden = shown !== "" && line.dataset.server !== shown;
          this.#lines.append(line);
        }
        break;
      }
      case "exec-result": {
        const row = this.#fragment(data).querySelector("tr[data-server-row]");
        const old = row && this.#results?.querySelector(`tr[data-server-row="${CSS.escape(row.dataset.serverRow)}"]`);
        old?.replaceWith(row);
        break;
      }
      case "exec-ended":
        this.#showEnd(this.#fragment(data));
        this.#ended = true;
        break;
      case "ended":
        // The session ended: the page, loaded again, goes to sign in.
        this.#ended = true;
        window.location.reload();
        break;
    }
  }

  // #showEnd replaces the servers with results, a command's servers and
  // their results once it ended, and says how it ended, as their
  // [data-end] does.
  #showEnd(results) {
    this.#results?.replaceChildren(results);
    this.#say(this.#results?.querySelector("[data-exec] [data-end]")?.textContent.trim());
  }

  // #fillFilter gives the filter an option for each of the command's
  // servers, as its results' rows name them.
  #fillFilter() {
    if (!this.#filter || !this.#results) {
      return;
    }
    for (const row of this.#results.querySelectorAll("tr[data-server-row]")) {
      const option = document.createElement("option");
      option.value = row.dataset.serverRow;
      option.textContent = row.cells[0]?.textContent.trim() ?? row.dataset.serverRow;
      this.#filter.append(option);
    }
  }

  // #filtered shows the lines of the server that the filter chose, or
  // every line.
  #filtered = () => {
    const shown = this.#filter.value;
    for (const line of this.#lines?.children ?? []) {
      line.hidden = shown !== "" && line.dataset.server !== shown;
    }
  };

  // #poll gets the command's record until it ended, and shows its
  // results: Stop, or a lost connection, ended the stream before its
  // ended event came.
  async #poll(controller) {
    const path = this.#results?.querySelector("[data-exec]")?.dataset.resultsPath;
    if (!path) {
      this.#done(controller, this.#stopped ? this.dataset.stopped : this.dataset.lost);
      return;
    }
    for (let i = 0; i < pollTries; i++) {
      await new Promise((resolve) => setTimeout(resolve, pollEvery));
      if (this.#controller !== controller) {
        return;
      }
      try {
        const response = await fetch(path, { headers: { Accept: "text/html" }, cache: "no-store" });
        if (response.redirected || !response.ok) {
          break;
        }
        const results = this.#fragment(await response.text());
        if (results.querySelector('[data-exec][data-state="ended"]')) {
          this.#showEnd(results);
          this.#done(controller);
          return;
        }
      } catch {
        // The next try.
      }
    }
    this.#done(controller, this.#stopped ? this.dataset.stopped : this.dataset.lost);
  }

  // #done ends the command's run on the page: Run can run another, and the
  // status says message, unless it's undefined.
  #done(controller, message) {
    if (this.#controller !== controller) {
      return;
    }
    this.#controller = null;
    this.#busy(false);
    if (message !== undefined) {
      this.#say(message);
    }
  }

  // #stopClicked ends the stream, which ends the command.
  #stopClicked = () => {
    if (!this.#running) {
      return;
    }
    this.#stopped = true;
    this.#say(this.dataset.stopping);
    this.#controller.abort();
  };

  // #leaving asks before leaving the page while a command runs: leaving
  // ends it.
  #leaving = (event) => {
    if (this.#running && !this.#ended) {
      event.preventDefault();
      event.returnValue = "";
    }
  };

  // #hidden ends the stream as the page goes, as the browser would.
  #hidden = () => {
    this.#controller?.abort();
  };

  // #restored, for a page that the browser restores from its back-forward
  // cache, says that the command it ran ended with the page.
  #restored = (event) => {
    if (event.persisted && this.#running) {
      this.#done(this.#controller, this.dataset.lost);
    }
  };
}

customElements.define("server-command", ServerCommand);
