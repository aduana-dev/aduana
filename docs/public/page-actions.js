// Adds two actions under the title of each docs page:
// "Download PDF" opens the print dialog, where the reader chooses "Save as PDF".
// "Ask Claude" opens claude.ai with a question prefilled, naming the page and including an excerpt.
// Nothing is sent until the reader submits the question on claude.ai.
(function () {
  var EXCERPT_CHARS = 1200;

  var style = document.createElement("style");
  style.textContent = [
    ".pa-actions { display: flex; flex-wrap: wrap; gap: 0.5rem; margin: 0 0 1.5rem; }",
    ".pa-actions a, .pa-actions button { display: inline-flex; align-items: center; gap: 0.4rem;",
    "  padding: 0.35rem 0.75rem; border: 1px solid var(--sl-color-gray-5, currentColor); border-radius: 0.375rem;",
    "  background: transparent; color: var(--sl-color-text, inherit); font: inherit; font-size: 0.875rem;",
    "  text-decoration: none; cursor: pointer; }",
    ".pa-actions a:hover, .pa-actions button:hover, .pa-actions a:focus-visible, .pa-actions button:focus-visible {",
    "  border-color: var(--sl-color-accent, currentColor); color: var(--sl-color-white, inherit); outline: none; }",
    ".pa-actions svg { width: 1em; height: 1em; flex: none; }",
    "@media print { .pa-actions { display: none !important; } }",
  ].join("\n");
  document.head.appendChild(style);

  var ICON_PDF =
    '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">' +
    '<path d="M12 3v12m0 0 4-4m-4 4-4-4M5 21h14"/></svg>';
  var ICON_ASK =
    '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">' +
    '<path d="M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.6A8 8 0 1 1 21 12Z"/></svg>';

  function excerpt(root) {
    var text = (root ? root.textContent : "") || "";
    text = text.replace(/\s+/g, " ").trim();
    return text.length > EXCERPT_CHARS ? text.slice(0, EXCERPT_CHARS) + "…" : text;
  }

  function askUrl(title, pageUrl, root) {
    var prompt =
      'I am reading the aduana documentation page "' + title + '" (' + pageUrl + ').\n\n' +
      "Excerpt from the page:\n" + excerpt(root) + "\n\nMy question: ";
    return "https://claude.ai/new?q=" + encodeURIComponent(prompt);
  }

  function init() {
    // The splash homepage has a hero, not a page title; leave it alone.
    if (document.querySelector(".hero")) return;
    var title = document.querySelector("main h1#_top");
    if (!title || document.querySelector(".pa-actions")) return;

    var bar = document.createElement("div");
    bar.className = "pa-actions";

    var pdf = document.createElement("button");
    pdf.type = "button";
    pdf.innerHTML = ICON_PDF + "<span>Download PDF</span>";
    pdf.title = "Opens the print dialog. Choose “Save as PDF” as the destination.";
    pdf.addEventListener("click", function () { window.print(); });

    var ask = document.createElement("a");
    ask.href = askUrl(title.textContent.trim(), location.href, document.querySelector(".sl-markdown-content"));
    ask.target = "_blank";
    ask.rel = "noopener noreferrer";
    ask.innerHTML = ICON_ASK + "<span>Ask Claude about this page</span>";

    bar.appendChild(pdf);
    bar.appendChild(ask);
    title.insertAdjacentElement("afterend", bar);
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
