// Click a diagram or screenshot in the docs to open it full screen, where it can be zoomed and dragged.
// Keys: + / - zoom, 0 fits the window, Esc closes. Wheel zooms, drag pans.
(function () {
  var TARGETS = "pre.mermaid svg, .sl-markdown-content img";
  var MIN = 0.2;
  var MAX = 8;

  var style = document.createElement("style");
  style.textContent = [
    "pre.mermaid svg, .sl-markdown-content img { cursor: zoom-in; }",
    ".dz-overlay { position: fixed; inset: 0; z-index: 1000; background: rgb(0 0 0 / 0.78);",
    "  display: flex; align-items: center; justify-content: center; overflow: hidden; touch-action: none; }",
    ".dz-stage { position: absolute; left: 50%; top: 50%; padding: 24px; border-radius: 8px;",
    "  box-shadow: 0 10px 40px rgb(0 0 0 / 0.4);",
    "  transform-origin: center center; cursor: grab; user-select: none; }",
    ".dz-stage:active { cursor: grabbing; }",
    ".dz-stage > * { display: block; max-width: none !important; height: auto; pointer-events: none; }",
    ".dz-toolbar { position: fixed; top: 12px; right: 12px; display: flex; gap: 6px; z-index: 1001; }",
    ".dz-toolbar button { min-width: 36px; height: 36px; padding: 0 10px; border: 1px solid rgb(255 255 255 / 0.3);",
    "  border-radius: 6px; background: rgb(20 20 20 / 0.7); color: #fff; font: 600 16px/1 system-ui, sans-serif; cursor: pointer; }",
    ".dz-toolbar button:hover, .dz-toolbar button:focus-visible { background: rgb(60 60 60 / 0.9); outline: none; }",
    ".dz-hint { position: fixed; bottom: 12px; left: 50%; transform: translateX(-50%); color: #fff;",
    "  font: 13px/1.4 system-ui, sans-serif; opacity: 0.8; pointer-events: none; }",
    "html.dz-open { overflow: hidden; }",
  ].join("\n");
  document.head.appendChild(style);

  var current = null;

  // The page's effective background and text colour, read from the document.
  function pageSurface() {
    var bodyStyle = getComputedStyle(document.body);
    var bg = bodyStyle.backgroundColor;
    if (!bg || bg === "rgba(0, 0, 0, 0)" || bg === "transparent") {
      bg = getComputedStyle(document.documentElement).backgroundColor;
    }
    if (!bg || bg === "rgba(0, 0, 0, 0)" || bg === "transparent") {
      bg = "#fff";
    }
    return { background: bg, color: bodyStyle.color || "#000" };
  }

  function open(source) {
    if (current) return;
    var returnFocus = document.activeElement;

    var overlay = document.createElement("div");
    overlay.className = "dz-overlay";
    overlay.setAttribute("role", "dialog");
    overlay.setAttribute("aria-modal", "true");
    overlay.setAttribute("aria-label", "Enlarged view");

    var stage = document.createElement("div");
    stage.className = "dz-stage";
    // Use the page's own background and text colours, so diagrams drawn for the current theme
    // keep their contrast on the card.
    var surface = pageSurface();
    stage.style.background = surface.background;
    stage.style.color = surface.color;

    var w, h;
    var clone = source.cloneNode(true);
    if (source.tagName.toLowerCase() === "svg") {
      var vb = source.viewBox && source.viewBox.baseVal;
      w = (vb && vb.width) || source.getBoundingClientRect().width;
      h = (vb && vb.height) || source.getBoundingClientRect().height;
      clone.removeAttribute("width");
      clone.removeAttribute("height");
      clone.style.width = w + "px";
      clone.style.height = h + "px";
      clone.style.maxWidth = "none";
    } else {
      w = source.naturalWidth || source.width;
      h = source.naturalHeight || source.height;
      clone.removeAttribute("width");
      clone.removeAttribute("height");
      clone.style.width = w + "px";
      clone.style.height = h + "px";
      clone.removeAttribute("srcset");
      clone.removeAttribute("sizes");
    }
    // Mermaid colours each diagram with a <style> rule keyed to the svg's id. Give the copy its own
    // id and duplicate those rules, otherwise the copy loses its colours.
    var copyStyles = [];
    if (source.tagName.toLowerCase() === "svg" && source.id) {
      var oldId = source.id;
      var newId = oldId + "-zoom";
      clone.id = newId;
      Array.prototype.forEach.call(document.querySelectorAll("style"), function (st) {
        if (st.textContent.indexOf("#" + oldId) === -1) return;
        var copy = document.createElement("style");
        copy.textContent = st.textContent.split("#" + oldId).join("#" + newId);
        copyStyles.push(copy);
      });
    } else {
      clone.removeAttribute("id");
    }
    copyStyles.forEach(function (st) { document.head.appendChild(st); });
    stage.appendChild(clone);
    overlay.appendChild(stage);

    var toolbar = document.createElement("div");
    toolbar.className = "dz-toolbar";
    var buttons = [
      ["Zoom in", "+", function () { zoomBy(1.25); }],
      ["Zoom out", "−", function () { zoomBy(1 / 1.25); }],
      ["Fit to window", "Fit", function () { fit(); }],
      ["Close", "×", function () { close(); }],
    ];
    buttons.forEach(function (b) {
      var btn = document.createElement("button");
      btn.type = "button";
      btn.setAttribute("aria-label", b[0]);
      btn.title = b[0];
      btn.textContent = b[1];
      btn.addEventListener("click", function (e) { e.stopPropagation(); b[2](); });
      toolbar.appendChild(btn);
    });
    overlay.appendChild(toolbar);

    var hint = document.createElement("div");
    hint.className = "dz-hint";
    hint.textContent = "Scroll or + / − to zoom · drag to pan · Esc to close";
    overlay.appendChild(hint);

    var fitScale = 1;
    var scale = 1, tx = 0, ty = 0;

    function apply() {
      stage.style.transform = "translate(-50%, -50%) translate(" + tx + "px, " + ty + "px) scale(" + scale + ")";
    }
    function computeFit() {
      var vw = window.innerWidth, vh = window.innerHeight;
      var cw = w + 48, ch = h + 48;
      return Math.min(1, (vw * 0.92) / cw, (vh * 0.85) / ch);
    }
    function fit() {
      fitScale = computeFit();
      scale = fitScale; tx = 0; ty = 0; apply();
    }
    function zoomBy(f) {
      scale = Math.min(MAX, Math.max(MIN, scale * f));
      apply();
    }
    function close() {
      copyStyles.forEach(function (st) { st.remove(); });
      document.removeEventListener("keydown", onKey, true);
      document.documentElement.classList.remove("dz-open");
      overlay.remove();
      current = null;
      if (returnFocus && returnFocus.focus) returnFocus.focus();
    }
    function onKey(e) {
      if (e.key === "Escape") { e.preventDefault(); close(); }
      else if (e.key === "+" || e.key === "=") { e.preventDefault(); zoomBy(1.25); }
      else if (e.key === "-" || e.key === "_") { e.preventDefault(); zoomBy(1 / 1.25); }
      else if (e.key === "0") { e.preventDefault(); fit(); }
      else if (e.key === "Tab") {
        // Keep focus inside the dialog.
        var focusables = Array.prototype.slice.call(toolbar.querySelectorAll("button"));
        var first = focusables[0], last = focusables[focusables.length - 1];
        if (e.shiftKey && document.activeElement === first) { e.preventDefault(); last.focus(); }
        else if (!e.shiftKey && document.activeElement === last) { e.preventDefault(); first.focus(); }
      }
    }

    overlay.addEventListener("click", function (e) {
      if (e.target === overlay) close();
    });
    overlay.addEventListener("wheel", function (e) {
      e.preventDefault();
      zoomBy(Math.exp(-e.deltaY * 0.0015));
    }, { passive: false });

    var drag = null;
    stage.addEventListener("pointerdown", function (e) {
      drag = { x: e.clientX, y: e.clientY, tx: tx, ty: ty };
      stage.setPointerCapture(e.pointerId);
    });
    stage.addEventListener("pointermove", function (e) {
      if (!drag) return;
      tx = drag.tx + (e.clientX - drag.x);
      ty = drag.ty + (e.clientY - drag.y);
      apply();
    });
    stage.addEventListener("pointerup", function () { drag = null; });
    stage.addEventListener("pointercancel", function () { drag = null; });

    document.addEventListener("keydown", onKey, true);
    document.documentElement.classList.add("dz-open");
    document.body.appendChild(overlay);
    current = { close: close };
    fit();
    toolbar.querySelector("button").focus();
  }

  document.addEventListener("click", function (e) {
    if (!(e.target instanceof Element)) return;
    var el = e.target.closest(TARGETS);
    if (!el) return;
    if (el.closest("a")) return; // images that are links keep their link
    if (el.tagName.toLowerCase() === "img" && !el.complete) return;
    e.preventDefault();
    open(el);
  });
})();
