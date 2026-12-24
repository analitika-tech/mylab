// <local-time zone="Europe/Sarajevo"> shows a schedule's times in the
// viewer's own time zone too, the browser's, beside the job's and UTC, which
// the page renders (UI-52). It fills each <time data-local-time datetime>
// inside it with its time in the browser's time zone, "Sun 2026-12-21 20:00
// EST", each [data-local-zone] with the zone's name, and shows each
// [data-local], which the page renders hidden. Where the browser's time zone
// gives the same times as the job's or as UTC, it shows nothing more.
// Without this script, the times show in the job's time zone and in UTC.
// Elements that htmx swaps in, as a job's form's next times, fill
// themselves too. docs/GUIDE.md describes it.

// browserZone returns the browser's IANA time zone, or "".
function browserZone() {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || "";
  } catch {
    return "";
  }
}

// format returns date in zone as the pages show a time, with its weekday
// and its zone's abbreviation, or "" when the browser doesn't know zone.
function format(date, zone) {
  try {
    const parts = {};
    for (const p of new Intl.DateTimeFormat("en-US", {
      timeZone: zone,
      weekday: "short",
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      hourCycle: "h23",
      timeZoneName: "short",
    }).formatToParts(date)) {
      parts[p.type] = p.value;
    }
    return `${parts.weekday} ${parts.year}-${parts.month}-${parts.day} ${parts.hour}:${parts.minute} ${parts.timeZoneName}`;
  } catch {
    return "";
  }
}

// wallClock returns date in zone without its abbreviation, to compare two
// zones' times by what their clocks show.
function wallClock(date, zone) {
  return format(date, zone).split(" ").slice(0, 3).join(" ");
}

class LocalTime extends HTMLElement {
  connectedCallback() {
    const zone = browserZone();
    if (!zone) {
      return;
    }
    const times = [...this.querySelectorAll("time[data-local-time]")];
    const dates = times.map((t) => new Date(t.dateTime));
    if (dates.some((d) => Number.isNaN(d.getTime()))) {
      return;
    }
    // The viewer's clock shows what the job's, or UTC, does: no more to say.
    const job = this.getAttribute("zone") || "UTC";
    for (const other of [job, "UTC"]) {
      if (dates.every((d) => wallClock(d, zone) === wallClock(d, other))) {
        return;
      }
    }
    times.forEach((t, i) => {
      t.textContent = format(dates[i], zone);
    });
    for (const z of this.querySelectorAll("[data-local-zone]")) {
      z.textContent = zone;
    }
    for (const e of this.querySelectorAll("[data-local]")) {
      e.hidden = false;
    }
  }
}

customElements.define("local-time", LocalTime);
