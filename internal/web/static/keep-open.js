// <keep-open name="…"> keeps the user's choice of which <details data-key>
// inside it are open across the swaps of a live region that replaces it,
// such as the Cluster page's stacks, which every snapshot renders open: a
// new element puts back what the user opened or closed in the one before
// it, by name and key. The choices live as long as the page does. Without
// this script, the stacks render as the server has them. docs/GUIDE.md
// describes it.

// choices are the details' states that the user chose, by the element's
// name, then by the details' key: true for open.
const choices = new Map();

class KeepOpen extends HTMLElement {
  connectedCallback() {
    const name = this.getAttribute("name") || "";
    if (!choices.has(name)) {
      choices.set(name, new Map());
    }
    const chosen = choices.get(name);
    for (const d of this.querySelectorAll("details[data-key]")) {
      if (chosen.has(d.dataset.key)) {
        d.open = chosen.get(d.dataset.key);
      }
    }
    if (this.listening) {
      return;
    }
    this.listening = true;
    // A toggle doesn't bubble: it's caught on its way down.
    this.addEventListener(
      "toggle",
      (e) => {
        const d = e.target;
        if (d instanceof HTMLDetailsElement && d.dataset.key) {
          chosen.set(d.dataset.key, d.open);
        }
      },
      true,
    );
  }
}

customElements.define("keep-open", KeepOpen);
