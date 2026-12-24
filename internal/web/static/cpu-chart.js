// <cpu-chart> draws a host's CPU use, in percent of all its cores, over the
// last five minutes: a line on a fixed 0 to 100 % axis, in the SVG that the
// page renders inside it, whose [data-line] and [data-area] paths it fills
// in. It draws no axis or text of its own: the page has them, and says the
// current value in words, since the chart is decorative.
//
// Its points live in the browser only, so it starts empty when the page
// opens. Each comes from a <cpu-point for="chart-id"> that the page, or a
// swap of a live page, brings in, with data attributes:
//
//   - data-key: the report's collected_at; a report already plotted is
//     ignored, as a poll gets the same report until the next comes;
//   - data-age-ms: how old the report is, which places it on the time axis,
//     from the browser's clock;
//   - data-percent: the CPU's use; without it, the point is a gap, as when
//     the worker is unavailable, or its CPU's collector failed.
//
// A gap breaks the line, which is never drawn down to zero, and so does a
// wait between two points of over 2.5 times the reports' interval, the
// interval attribute, in seconds. htmx keeps the chart across swaps
// (hx-preserve), with its points. One timer moves every chart along, each
// second, and stops once the page has none. docs/GUIDE.md describes it.

// span is the time that a chart shows, in milliseconds, and width and
// height the size of its SVG's viewBox.
const span = 5 * 60 * 1000;
const width = 300;
const height = 100;

// charts are the connected charts, which the timer draws.
const charts = new Set();
let timer = 0;

function tick() {
  for (const chart of charts) {
    chart.draw();
  }
}

class CPUChart extends HTMLElement {
  constructor() {
    super();
    // points are the chart's points, by time: at, the browser's time in
    // milliseconds, percent, or null for a gap, and key, or "".
    this.points = [];
    this.keys = new Set();
  }

  connectedCallback() {
    charts.add(this);
    if (!timer) {
      timer = setInterval(tick, 1000);
    }
    this.draw();
  }

  disconnectedCallback() {
    charts.delete(this);
    if (charts.size === 0) {
      clearInterval(timer);
      timer = 0;
    }
  }

  // connectedMoveCallback keeps the chart as it is while htmx moves it,
  // with moveBefore, to keep it across a swap.
  connectedMoveCallback() {}

  // interval returns the reports' interval, in milliseconds: 10 seconds,
  // unless the interval attribute says otherwise.
  interval() {
    const seconds = Number(this.getAttribute("interval"));
    return (seconds > 0 ? seconds : 10) * 1000;
  }

  // add adds the point at the time at, with percent, or null for a gap,
  // unless the point with key, if it has one, is already there.
  add(at, percent, key) {
    if (key) {
      if (this.keys.has(key)) {
        return;
      }
      this.keys.add(key);
    }
    this.points.push({ at, percent, key });
    this.points.sort((a, b) => a.at - b.at);
    this.draw();
  }

  // draw draws the points of the last five minutes, and forgets those
  // before, but the last, from which the line comes in.
  draw() {
    const line = this.querySelector("[data-line]");
    const area = this.querySelector("[data-area]");
    if (!line || !area) {
      return;
    }
    const start = Date.now() - span;
    const before = this.points.findLastIndex((p) => p.at <= start);
    for (const p of this.points.splice(0, Math.max(before, 0))) {
      this.keys.delete(p.key);
    }

    const x = (at) => ((at - start) / span) * width;
    const y = (percent) => height - (Math.min(Math.max(percent, 0), 100) / 100) * height;
    const runs = [];
    let run = null;
    let previous = null;
    for (const p of this.points) {
      if (p.percent === null || (previous && p.at - previous.at > 2.5 * this.interval())) {
        run = null;
      }
      if (p.percent !== null) {
        if (!run) {
          run = [];
          runs.push(run);
        }
        run.push([x(p.at), y(p.percent)]);
      }
      previous = p;
    }

    let d = "";
    let fill = "";
    for (let r of runs) {
      // A point on its own is a short dash, so that it shows.
      if (r.length === 1) {
        r = [[r[0][0] - 1, r[0][1]], [r[0][0] + 1, r[0][1]]];
      }
      const path = r.map(([px, py], i) => `${i ? "L" : "M"}${px.toFixed(2)} ${py.toFixed(2)}`).join("");
      d += path;
      fill += `${path}V${height}H${r[0][0].toFixed(2)}Z`;
    }
    if (line.getAttribute("d") !== d) {
      line.setAttribute("d", d);
      area.setAttribute("d", fill);
    }
  }
}

// <cpu-point> gives its chart, the <cpu-chart> whose ID its for attribute
// has, a point, once it's connected. It waits for the end of the task that
// connected it, since htmx puts a preserved chart back only once it has
// swapped the rest in.
class CPUPoint extends HTMLElement {
  connectedCallback() {
    queueMicrotask(() => this.give());
  }

  give() {
    if (this.given || !this.isConnected) {
      return;
    }
    const chart = document.getElementById(this.getAttribute("for"));
    if (!(chart instanceof CPUChart)) {
      return;
    }
    this.given = true;
    const age = Number(this.dataset.ageMs);
    const at = Date.now() - (age > 0 ? age : 0);
    const raw = this.dataset.percent;
    const percent = raw === undefined || raw === "" ? null : Number(raw);
    chart.add(at, Number.isFinite(percent) ? percent : null, this.dataset.key || "");
  }
}

customElements.define("cpu-chart", CPUChart);
customElements.define("cpu-point", CPUPoint);
