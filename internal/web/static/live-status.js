// live-status says, inside a live region (DESIGN §13, docs/GUIDE.md), while
// the region's stream reconnects after a drop: htmx's SSE extension fires
// htmx:sseError on the region's element when its stream fails, and
// htmx:sseOpen once it's open again. Without the script, the region still
// reconnects; it only doesn't say so.
class LiveStatus extends HTMLElement {
  connectedCallback() {
    const region = this.closest("[sse-connect]");
    if (!region) {
      return;
    }
    this.onError = () => {
      this.textContent = "Reconnecting…";
    };
    this.onOpen = () => {
      this.textContent = "";
    };
    region.addEventListener("htmx:sseError", this.onError);
    region.addEventListener("htmx:sseOpen", this.onOpen);
    this.region = region;
  }

  disconnectedCallback() {
    if (this.region) {
      this.region.removeEventListener("htmx:sseError", this.onError);
      this.region.removeEventListener("htmx:sseOpen", this.onOpen);
    }
  }
}

customElements.define("live-status", LiveStatus);
