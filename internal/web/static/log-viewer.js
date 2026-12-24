// <log-viewer> shows a service's log lines, which htmx's SSE extension
// appends to its list, the element with data-lines, as they come.
//
// It keeps the latest max-lines of them, 10,000 by default, and drops the
// oldest, so that a page that follows logs for hours doesn't grow without
// end. While the list is scrolled to its end, it stays there as lines
// come; once the user scrolls up, it stays put, and Scroll to end goes
// back. Pause holds the lines that come aside, up to the same number,
// and Resume appends them. The buttons are rendered hidden: without the
// script, the lines still append, and nothing is dropped or held. A line
// count says how many lines the list has, and how many are held; the
// status, which screen readers announce, says when it's paused or
// resumed. docs/GUIDE.md describes it.
class LogViewer extends HTMLElement {
  // #list is the list of lines, #held the lines that came while paused,
  // and #stick whether the list follows its end.
  #list = null;
  #held = [];
  #paused = false;
  #stick = true;
  #observer = null;

  connectedCallback() {
    this.#list = this.querySelector("[data-lines]");
    if (!this.#list) {
      return;
    }
    this.#observer = new MutationObserver(this.#added);
    this.#observer.observe(this.#list, { childList: true });
    this.#list.addEventListener("scroll", this.#scrolled);
    this.#button("pause")?.addEventListener("click", this.#toggle);
    this.#button("end")?.addEventListener("click", this.#toEnd);
    for (const button of this.querySelectorAll("button[data-action]")) {
      button.hidden = false;
    }
    this.#trim();
    this.#count();
  }

  disconnectedCallback() {
    this.#observer?.disconnect();
    this.#list?.removeEventListener("scroll", this.#scrolled);
    this.#button("pause")?.removeEventListener("click", this.#toggle);
    this.#button("end")?.removeEventListener("click", this.#toEnd);
  }

  #button(action) {
    return this.querySelector(`button[data-action="${action}"]`);
  }

  // #max is the most lines that the list keeps, and that a pause holds.
  #max() {
    const n = Number.parseInt(this.getAttribute("max-lines") ?? "", 10);
    return Number.isInteger(n) && n > 0 ? n : 10000;
  }

  // #added takes the lines that htmx appended: while paused, it holds
  // them aside; otherwise it drops the oldest beyond the most, and
  // follows the end.
  #added = (records) => {
    if (this.#paused) {
      for (const record of records) {
        for (const node of record.addedNodes) {
          if (node.parentNode === this.#list) {
            this.#list.removeChild(node);
            this.#held.push(node);
          }
        }
      }
      // The removals above are records too, which change nothing.
      this.#observer.takeRecords();
      const over = this.#held.length - this.#max();
      if (over > 0) {
        this.#held.splice(0, over);
      }
    } else {
      this.#trim();
      this.#follow();
    }
    this.#count();
  };

  // #trim drops the oldest lines beyond the most.
  #trim() {
    const max = this.#max();
    while (this.#list.childElementCount > max) {
      this.#list.firstElementChild.remove();
    }
    // Text between lines, which a swap may leave, isn't a line.
    for (const node of [...this.#list.childNodes]) {
      if (node.nodeType === Node.TEXT_NODE && node.textContent.trim() === "") {
        node.remove();
      }
    }
    this.#observer?.takeRecords();
  }

  // #follow scrolls the list to its end, unless the user scrolled up.
  #follow() {
    if (this.#stick) {
      this.#list.scrollTop = this.#list.scrollHeight;
    }
  }

  // #scrolled notes whether the user left the list at its end.
  #scrolled = () => {
    const l = this.#list;
    this.#stick = l.scrollHeight - l.scrollTop - l.clientHeight < 8;
  };

  // #toEnd scrolls to the end, which the list then follows.
  #toEnd = () => {
    this.#stick = true;
    this.#follow();
  };

  // #toggle pauses the list, or resumes it, with the lines held meanwhile.
  #toggle = () => {
    this.#paused = !this.#paused;
    const button = this.#button("pause");
    if (button) {
      button.textContent = this.#paused ? "Resume" : "Pause";
      button.setAttribute("aria-pressed", String(this.#paused));
    }
    if (!this.#paused) {
      this.#list.append(...this.#held.splice(0));
      this.#trim();
      this.#follow();
    }
    this.#say(this.#paused ? "Paused: new lines are held until you resume." : "Resumed.");
    this.#count();
  };

  // #count says how many lines the list has, and how many are held.
  #count() {
    const count = this.querySelector("[data-count]");
    if (!count) {
      return;
    }
    const n = this.#list.childElementCount;
    let text = `${n.toLocaleString("en")} ${n === 1 ? "line" : "lines"}`;
    if (this.#paused) {
      text += `, ${this.#held.length.toLocaleString("en")} held`;
    }
    count.textContent = text;
  }

  // #say puts message in the status, which screen readers announce.
  #say(message) {
    const status = this.querySelector('[role="status"]');
    if (status) {
      status.textContent = message;
    }
  }
}

customElements.define("log-viewer", LogViewer);
