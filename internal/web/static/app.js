// The pages work without this. It adds copy buttons, and shows times in the
// reader's own time zone.
"use strict";

for (const t of document.querySelectorAll("time")) {
  const local = new Date(t.dateTime).toLocaleString(undefined, {
    year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit",
  });
  if ("local" in t.dataset) t.textContent = local;
  else t.title = local;
}

if (navigator.clipboard) { // not there without HTTPS, as on the local door
  for (const b of document.querySelectorAll("button[data-copy]")) {
    b.hidden = false;
    b.addEventListener("click", async () => {
      let said = "Copied";
      try {
        await navigator.clipboard.writeText(document.getElementById(b.dataset.copy).textContent);
      } catch {
        said = "Not copied";
      }
      b.textContent = said;
      document.getElementById("copied").textContent = said;
      setTimeout(() => {
        b.textContent = "Copy";
        document.getElementById("copied").textContent = "";
      }, 2000);
    });
  }
}
