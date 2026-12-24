// <copy-button> copies the text of an element of the page to the clipboard.
//
// Its for attribute names the element, by its id, whose text it copies, such
// as an SSH key's public key, or, for a field, such as a playbook's content,
// whose value it copies, as it is when the button is pressed. The page renders it hidden, with a button and
// a status inside it. It shows itself only where the browser lets a page
// write to the clipboard, which browsers do only in a secure context: over
// HTTPS, or from localhost. Elsewhere, the text is still there to select and
// copy. Once the button is pressed, the status says whether the text was
// copied, and screen readers announce it; it clears itself after a few
// seconds. docs/GUIDE.md describes it.
class CopyButton extends HTMLElement {
  // #timer clears the status.
  #timer = 0;

  connectedCallback() {
    if (!window.isSecureContext || !navigator.clipboard?.writeText) {
      return;
    }
    this.querySelector("button")?.addEventListener("click", this.#copy);
    this.hidden = false;
  }

  disconnectedCallback() {
    this.querySelector("button")?.removeEventListener("click", this.#copy);
    clearTimeout(this.#timer);
  }

  // #copy copies the text of the element that the for attribute names, or
  // its value, if it's a field: without the spaces around it, unless the
  // element has the exact attribute, as a document's has.
  #copy = async () => {
    const source = document.getElementById(this.getAttribute("for") ?? "");
    if (!source) {
      return;
    }
    const isField = source instanceof HTMLTextAreaElement || source instanceof HTMLInputElement;
    const text = isField ? source.value : source.textContent;
    try {
      await navigator.clipboard.writeText(this.hasAttribute("exact") ? text : text.trim());
      this.#say("Copied.");
    } catch {
      this.#say("Not copied. Select the text and copy it.");
    }
  };

  // #say puts message in the status, until the timer clears it.
  #say(message) {
    const status = this.querySelector('[role="status"]');
    if (!status) {
      return;
    }
    status.textContent = message;
    clearTimeout(this.#timer);
    this.#timer = setTimeout(() => {
      status.textContent = "";
    }, 4000);
  }
}

customElements.define("copy-button", CopyButton);
