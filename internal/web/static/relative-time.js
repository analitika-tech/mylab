// <relative-time> shows the time of the <time datetime> inside it relative to
// now, such as "5 seconds ago" or "in 2 minutes", and keeps it up to date by
// itself, not only when the page changes. The page renders the time in UTC,
// to the minute, with the full time, in UTC to the second, as its title,
// which shows on hover; without this script, the time stays as rendered.
// Elements that a live page adds later, such as a row that htmx swaps in,
// update too. One timer updates every element, each second, and stops once
// the page has none. docs/GUIDE.md describes it.

// format words a time's distance from now in English: "now", "5 seconds
// ago", "yesterday", "in 3 hours".
const format = new Intl.RelativeTimeFormat("en", { numeric: "auto" });

// units are the units of a distance, each with its length in seconds and
// the distance from which the next unit takes over.
const units = [
  { unit: "second", seconds: 1, until: 45 },
  { unit: "minute", seconds: 60, until: 45 * 60 },
  { unit: "hour", seconds: 3600, until: 22 * 3600 },
  { unit: "day", seconds: 86400, until: 26 * 86400 },
  { unit: "month", seconds: 30 * 86400, until: 320 * 86400 },
  { unit: "year", seconds: 365 * 86400, until: Infinity },
];

// relative words the time at ms, a time in milliseconds since the epoch,
// relative to now.
function relative(ms) {
  const seconds = Math.round((ms - Date.now()) / 1000);
  const distance = Math.abs(seconds);
  const u = units.find((u) => distance < u.until);
  return format.format(Math.round(seconds / u.seconds), u.unit);
}

// elements are the connected elements, which the timer updates.
const elements = new Set();
let timer = 0;

function tick() {
  for (const element of elements) {
    element.update();
  }
}

class RelativeTime extends HTMLElement {
  connectedCallback() {
    elements.add(this);
    if (!timer) {
      timer = setInterval(tick, 1000);
    }
    this.update();
  }

  disconnectedCallback() {
    elements.delete(this);
    if (elements.size === 0) {
      clearInterval(timer);
      timer = 0;
    }
  }

  // update shows the time relative to now, if the element has one.
  update() {
    const time = this.querySelector("time[datetime]");
    const ms = time ? Date.parse(time.dateTime) : NaN;
    if (Number.isNaN(ms)) {
      return;
    }
    const text = relative(ms);
    if (time.textContent !== text) {
      time.textContent = text;
    }
  }
}

customElements.define("relative-time", RelativeTime);
