// <doc-tabs> shows a group of a docs page's tabs (DOC-01), such as a task's
// steps in the web UI and with labctl, one tab at a time.
//
// The API renders the group: its list of tabs, hidden, then each tab's
// panel, under its label. Without the script, every panel shows, one after
// the other, so nothing is lost. The script shows the list, hides the
// labels and every panel but the selected one, and moves between the tabs
// as WAI-ARIA's tabs pattern has it: Left and Right, Home and End, with
// automatic activation. Choosing a tab chooses it in every group of the page
// that has one with its id, without moving the tab under the pointer, and
// the browser remembers the choice for the next page: the ids chosen last,
// of which a group selects the first that it has, else its first tab.
// docs/GUIDE.md describes it.

// storageKey holds the ids chosen last, the latest first.
const storageKey = "mylab.docs.tabs";

// remembered returns the ids chosen last, or none where the browser keeps
// nothing.
function remembered() {
  try {
    const ids = JSON.parse(localStorage.getItem(storageKey) ?? "[]");
    return Array.isArray(ids) ? ids.filter((id) => typeof id === "string") : [];
  } catch {
    return [];
  }
}

// remember puts id first among the ids chosen last, which keeps 20.
function remember(id) {
  const ids = [id, ...remembered().filter((other) => other !== id)].slice(0, 20);
  try {
    localStorage.setItem(storageKey, JSON.stringify(ids));
  } catch {
    // The choice holds for this page.
  }
}

// chosen is the event that a group sends to the others when a tab is
// chosen, with the tab's id.
const chosen = "doc-tabs:chosen";

class DocTabs extends HTMLElement {
  connectedCallback() {
    const list = this.querySelector(':scope > [role="tablist"]');
    const tabs = this.#tabs();
    if (!list || tabs.length === 0 || tabs.some((tab) => !this.#panel(tab))) {
      return;
    }
    for (const tab of tabs) {
      const panel = this.#panel(tab);
      panel.setAttribute("role", "tabpanel");
      panel.setAttribute("aria-labelledby", tab.id);
      panel.tabIndex = 0;
      const label = panel.querySelector(":scope > .doc-tab-label");
      if (label) {
        label.hidden = true;
      }
    }
    list.addEventListener("click", this.#click);
    list.addEventListener("keydown", this.#keydown);
    document.addEventListener(chosen, this.#other);
    const ids = remembered();
    this.#select(ids.find((id) => this.#tab(id)) ?? tabs[0].dataset.tab);
    list.hidden = false;
  }

  disconnectedCallback() {
    const list = this.querySelector(':scope > [role="tablist"]');
    list?.removeEventListener("click", this.#click);
    list?.removeEventListener("keydown", this.#keydown);
    document.removeEventListener(chosen, this.#other);
  }

  // #tabs returns the group's tabs, in their order.
  #tabs() {
    return [...this.querySelectorAll(':scope > [role="tablist"] > [role="tab"]')];
  }

  // #tab returns the group's tab with id, or undefined.
  #tab(id) {
    return this.#tabs().find((tab) => tab.dataset.tab === id);
  }

  // #panel returns a tab's panel, inside the group.
  #panel(tab) {
    const panel = document.getElementById(tab.getAttribute("aria-controls") ?? "");
    return panel?.parentElement === this ? panel : null;
  }

  // #select shows the tab with id, and hides the others, if the group has
  // it.
  #select(id) {
    if (!this.#tab(id)) {
      return;
    }
    for (const tab of this.#tabs()) {
      const selected = tab.dataset.tab === id;
      tab.setAttribute("aria-selected", String(selected));
      tab.tabIndex = selected ? 0 : -1;
      this.#panel(tab).hidden = !selected;
    }
  }

  // #choose selects the tab, in every group of the page, keeps it where it
  // is on the screen while the groups above it change height, and
  // remembers it.
  #choose(tab) {
    const id = tab.dataset.tab;
    const top = tab.getBoundingClientRect().top;
    this.#select(id);
    document.dispatchEvent(new CustomEvent(chosen, { detail: { id, from: this } }));
    window.scrollBy(0, tab.getBoundingClientRect().top - top);
    remember(id);
  }

  #click = (event) => {
    const tab = event.target.closest('[role="tab"]');
    if (tab && this.contains(tab)) {
      this.#choose(tab);
    }
  };

  #keydown = (event) => {
    const tabs = this.#tabs();
    const i = tabs.indexOf(event.target);
    if (i < 0) {
      return;
    }
    const next = {
      ArrowRight: tabs[(i + 1) % tabs.length],
      ArrowLeft: tabs[(i - 1 + tabs.length) % tabs.length],
      Home: tabs[0],
      End: tabs[tabs.length - 1],
    }[event.key];
    if (!next) {
      return;
    }
    event.preventDefault();
    this.#choose(next);
    next.focus();
  };

  // #other selects the tab that another group's choice names.
  #other = (event) => {
    if (event.detail?.from !== this && typeof event.detail?.id === "string") {
      this.#select(event.detail.id);
    }
  };
}

customElements.define("doc-tabs", DocTabs);
