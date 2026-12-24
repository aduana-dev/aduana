// Adds an "Ask Claude" button to the top bar. It opens claude.ai with the docs index (llms.txt)
// named in the prefilled question, so Claude reads the index and then the pages it needs.
// Nothing is sent until the reader submits the question on claude.ai.
(function () {
  // This script sits at the root of the docs, whatever path they are served under.
  var indexUrl = new URL("llms.txt", document.currentScript.src).href;

  var style = document.createElement("style");
  style.textContent = [
    ".ask-claude { display: inline-flex; align-items: center; gap: 0.4rem; align-self: center;",
    "  padding: 0.55rem 0.9rem; border-radius: 9px; background: var(--surface0, transparent);",
    "  color: var(--text, inherit); font: inherit; font-size: 0.875rem; font-weight: 600; line-height: 1.1;",
    "  text-decoration: none; white-space: nowrap; }",
    ".ask-claude:hover { background: var(--surface1, transparent); }",
    ".ask-claude svg { width: 1em; height: 1em; flex: none; }",
    "@media (max-width: 40rem) { .ask-claude .ask-claude-label { display: none; } }",
    "@media print { .ask-claude { display: none !important; } }",
  ].join("\n");
  document.head.appendChild(style);

  var ICON =
    '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">' +
    '<path d="M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.6A8 8 0 1 1 21 12Z"/></svg>';

  function askUrl() {
    var prompt =
      "Use the aduana documentation index at " + indexUrl + " to answer my questions about aduana. " +
      "Read the pages it links to as you need them.\n\nMy question: ";
    return "https://claude.ai/new?q=" + encodeURIComponent(prompt);
  }

  function init() {
    if (document.querySelector(".ask-claude")) return;
    // The top bar is a three-column grid (title, search, right group); a fourth item would wrap.
    // Put the button first inside the right group, which lays its items out in a row.
    var group = document.querySelector("header .right-group");
    if (!group) return;

    var link = document.createElement("a");
    link.className = "ask-claude";
    link.href = askUrl();
    link.target = "_blank";
    link.rel = "noopener noreferrer";
    link.setAttribute("aria-label", "Ask Claude about aduana");
    link.title = "Opens claude.ai with the aduana docs index, so Claude can answer from them";
    link.innerHTML = ICON + '<span class="ask-claude-label">Ask Claude</span>';

    group.insertBefore(link, group.firstChild);
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
