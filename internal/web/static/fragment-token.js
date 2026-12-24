// <fragment-token> posts the token of the link that opened the page.
//
// Links that carry a token, such as an emailed sign-in link, carry it in the
// URL's fragment, "#token=…", which browsers send neither to the server nor
// in a Referer header. This element takes the token out of the address bar
// and the history, puts it in the field named token of the form inside it,
// and posts the form, so the token travels only in a POST's body. The page
// renders the element hidden. It shows itself, with a notice inside it that
// says what's happening, while the post is on its way. Without a token in
// the fragment, it does nothing. docs/GUIDE.md describes it.
class FragmentToken extends HTMLElement {
  connectedCallback() {
    // A link that's pasted into the address bar of the page it opens, such
    // as the sign-in page that asked for the link, changes only the
    // fragment: the browser doesn't load the page again, but tells it.
    window.addEventListener("hashchange", this.#post);
    window.addEventListener("pageshow", this.#restored);
    this.#post();
  }

  disconnectedCallback() {
    window.removeEventListener("hashchange", this.#post);
    window.removeEventListener("pageshow", this.#restored);
  }

  // #post posts the fragment's token, if it has one.
  #post = () => {
    const token = new URLSearchParams(location.hash.slice(1)).get("token");
    if (!token) {
      return;
    }
    // Replace the history's entry for this page with one without the
    // fragment, so that neither the address bar nor the history keeps the
    // token for the next person at this browser.
    history.replaceState(history.state, "", location.pathname + location.search);
    const field = this.#field();
    if (!field) {
      return;
    }
    field.value = token;
    this.hidden = false;
    field.form.submit();
  };

  // #restored hides the element again, and forgets the token, when the
  // browser goes back to this page and restores it as it was left, from its
  // back-forward cache, without loading it again.
  #restored = (event) => {
    const field = this.#field();
    if (event.persisted && field) {
      field.value = "";
      this.hidden = true;
    }
  };

  // #field returns the form's field for the token, or null.
  #field() {
    const field = this.querySelector("form")?.elements.namedItem("token");
    return field instanceof HTMLInputElement ? field : null;
  }
}

customElements.define("fragment-token", FragmentToken);
