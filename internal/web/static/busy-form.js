// <busy-form> keeps the form inside it from being posted twice.
//
// Some posts take a while, such as one that probes a server over SSH, and a
// second press of a button, or of Enter, would post the form again before
// the next page loads. This element lets the form's first submission
// through, and stops those that follow, until the browser leaves the page.
// The button that posted the form says that the post is on its way: it
// shows the text of its data-busy attribute, such as "Probing…", instead of
// its own, and it's aria-disabled, which screen readers announce, while it
// keeps its focus. A submission that another script stopped doesn't count,
// and one that the browser's validation refuses never happens. When the
// browser goes back to the page, and restores it from its back-forward
// cache as it was left, the form can be posted again. docs/GUIDE.md
// describes it.
class BusyForm extends HTMLElement {
  // #posted says whether the form is on its way. #button is the button
  // that posted it, if it has a data-busy text, or null, and #content what
  // the button showed before.
  #posted = false;
  #button = null;
  #content = [];

  connectedCallback() {
    this.addEventListener("submit", this.#submit);
    window.addEventListener("pageshow", this.#restored);
  }

  disconnectedCallback() {
    this.removeEventListener("submit", this.#submit);
    window.removeEventListener("pageshow", this.#restored);
  }

  // #submit lets the first submission through, and stops the others.
  #submit = (event) => {
    if (this.#posted) {
      event.preventDefault();
      return;
    }
    if (event.defaultPrevented) {
      return;
    }
    this.#posted = true;
    const button = event.submitter;
    if (!(button instanceof HTMLButtonElement) || !button.dataset.busy) {
      return;
    }
    this.#button = button;
    this.#content = [...button.childNodes];
    button.replaceChildren(button.dataset.busy);
    button.setAttribute("aria-disabled", "true");
  };

  // #restored lets the form be posted again, with its button as it was,
  // when the browser restores the page from its back-forward cache.
  #restored = (event) => {
    if (!event.persisted || !this.#posted) {
      return;
    }
    this.#posted = false;
    if (this.#button) {
      this.#button.replaceChildren(...this.#content);
      this.#button.removeAttribute("aria-disabled");
    }
    this.#button = null;
    this.#content = [];
  };
}

customElements.define("busy-form", BusyForm);
