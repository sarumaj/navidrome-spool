// navidrome-spool's little script: what works without it works with it too, only quicker.
document.documentElement.classList.add("js");

// The Keep switches save at once: the form is sent when one is flipped.
document.querySelectorAll("form[data-autosave]").forEach((form) => {
  form.addEventListener("change", (event) => {
    if (!event.target.matches("input[type=checkbox]")) return;
    const note = form.querySelector(".saving-note");
    if (note) note.textContent = "Saving…";
    form.requestSubmit();
  });
});

// Buttons that undo something ask first.
document.querySelectorAll("[data-confirm]").forEach((el) => {
  el.addEventListener("click", (event) => {
    if (!window.confirm(el.dataset.confirm)) event.preventDefault();
  });
});

// Live: the counters, bars and the song being fetched follow the server every few seconds while
// the page is seen; the queue page reloads when its songs changed, unless the person is busy in it.
const live = document.body.dataset.live;
const setText = (root, selector, value) => {
  const el = root.querySelector(selector);
  if (el && el.textContent !== String(value)) el.textContent = value;
};
const width = (el, n) => {
  if (!el) return;
  el.className = el.className.replace(/\bw\d+\b/, "") + " w" + Math.max(0, Math.min(100, Math.round(n)));
};
const pct = (n, of) => (of > 0 ? (n * 100) / of : 0);
const fillBar = (root, l) => {
  ["done", "waiting", "review", "failed"].forEach((part) => {
    width(root.querySelector(`[data-b="${part}"]`), pct(l[part[0].toUpperCase() + part.slice(1)], l.Wanted));
    const n = root.querySelector(`[data-b="n-${part}"]`);
    if (n) {
      n.textContent = l[part[0].toUpperCase() + part.slice(1)];
      if (part !== "done") n.parentElement.hidden = !Number(n.textContent);
    }
  });
  const bar = root.querySelector('[data-b="bar"]');
  if (bar) bar.setAttribute("aria-label", `${l.Done} of ${l.Wanted} songs in Navidrome`);
};
const busy = () => {
  const a = document.activeElement;
  return (a && a.matches("input, textarea, select")) || document.querySelector("details[open] .small");
};
async function refresh() {
  if (document.visibilityState !== "visible") return;
  let s;
  try {
    const res = await fetch("/status.json", { credentials: "same-origin", cache: "no-store" });
    if (!res.ok) return;
    s = await res.json();
  } catch {
    return;
  }
  if (live === "queue" && s.queueKey !== document.body.dataset.queueKey && !busy()) {
    window.location.reload();
    return;
  }
  const st = s.stats;
  setText(document, '[data-s="done"]', st.Done);
  setText(document, '[data-s="inline"]', st.InLine);
  setText(document, '[data-s="later"]', st.Later);
  document.querySelectorAll('[data-s="review"]').forEach((el) => {
    el.textContent = st.Review;
    if (el.classList.contains("count")) el.hidden = !st.Review;
  });
  setText(document, '[data-s="failed"]', st.Failed);
  setText(document, '[data-s="eta"]', s.eta);
  const etaWrap = document.querySelector('[data-s="eta-wrap"]');
  if (etaWrap) etaWrap.hidden = !st.InLine;
  if (s.activity) setText(document, "[data-live-activity]", s.activity);
  const proxy = document.querySelector("[data-live-proxy]");
  if (proxy) proxy.hidden = s.proxyUp;
  const overall = document.querySelector(".overall");
  if (overall) {
    fillBar(overall, s.overall);
    setText(overall, '[data-o="done"]', s.overall.Done);
    setText(overall, '[data-o="wanted"]', s.overall.Wanted);
  }
  document.querySelectorAll("[data-list]").forEach((el) => {
    const l = s.lists[el.dataset.list];
    if (!l) return;
    el.hidden = !l.Wanted;
    fillBar(el, l);
  });
  const box = document.querySelector("[data-live-fetching]");
  if (box) {
    const f = s.fetching;
    box.hidden = !f;
    if (f) {
      setText(box, '[data-f="step"]', f.step);
      setText(box, '[data-f="title"]', f.title);
      setText(box, '[data-f="sub"]', (f.artists || []).join(", ") + (f.album ? " · " + f.album : ""));
      setText(box, '[data-f="started"]', f.started);
      const dl = box.querySelector('[data-f="download"]');
      dl.hidden = f.step !== "downloading";
      width(box.querySelector('[data-f="fill"]'), f.percent);
      box.querySelector('[data-f="bar"]').setAttribute("aria-valuenow", f.percent);
      setText(box, '[data-f="percent"]', f.percent + " %");
    }
  }
}
if (live) {
  setInterval(refresh, 3000);
  document.addEventListener("visibilitychange", refresh);
}
