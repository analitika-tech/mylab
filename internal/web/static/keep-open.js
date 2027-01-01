// <keep-open name="…"> keeps the user's choice of which <details data-key>
// inside it are open across the swaps of a live region that replaces it,
// such as the Cluster page's stacks, which every snapshot renders closed: a
// new element puts back what the user opened or closed in the one before
// it, by name and key. The choices live as long as the page does.
//
// With store="…", a key of the browser's localStorage, the browser
// remembers them for the next visits too: the keys of the details that the
// user left open. It's for details that the server renders closed, which
// one without a remembered key stays.
//
// The details whose id the page's address names, as a link to a stack does,
// opens once, as the page loads. That isn't the user's choice, so it isn't
// remembered. Without this script, the details render as the server has
// them. docs/GUIDE.md describes it.

// choices are the details' states that the user chose, by the element's
// name, then by the details' key: true for open.
const choices = new Map();

// linked is the id that the page's address names, until its details opened.
let linked = location.hash.slice(1);

// remembered returns the keys of the details that the user left open, or
// none where the browser keeps nothing.
function remembered(store) {
  try {
    const keys = JSON.parse(localStorage.getItem(store) ?? "[]");
    return Array.isArray(keys) ? keys.filter((key) => typeof key === "string") : [];
  } catch {
    return [];
  }
}

// remember adds key to the remembered ones, or takes it out once its
// details is closed. It reads them anew, since another tab may have changed
// them.
function remember(store, key, open) {
  const keys = remembered(store).filter((other) => other !== key);
  if (open) {
    keys.push(key);
  }
  try {
    if (keys.length > 0) {
      localStorage.setItem(store, JSON.stringify(keys));
    } else {
      localStorage.removeItem(store);
    }
  } catch {
    // The choice holds for this page.
  }
}

class KeepOpen extends HTMLElement {
  connectedCallback() {
    const name = this.getAttribute("name") || "";
    const store = this.getAttribute("store");
    if (!choices.has(name)) {
      choices.set(name, new Map(store ? remembered(store).map((key) => [key, true]) : []));
    }
    const chosen = choices.get(name);
    for (const d of this.querySelectorAll("details[data-key]")) {
      if (linked && d.id === linked) {
        linked = "";
        chosen.set(d.dataset.key, true);
      }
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
        // What the loop above opened toggles too, and is chosen already.
        if (!(d instanceof HTMLDetailsElement) || !d.dataset.key || chosen.get(d.dataset.key) === d.open) {
          return;
        }
        chosen.set(d.dataset.key, d.open);
        if (store) {
          remember(store, d.dataset.key, d.open);
        }
      },
      true,
    );
  }
}

customElements.define("keep-open", KeepOpen);
