package mdview

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"html/template"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

type pageData struct {
	Project            string
	Artifact           string
	RenderedHTML       template.HTML
	SourceBase64       string
	CoordinateManifest template.JS
	HasMermaid         bool
	HasPlantUML        bool
}

var pageTemplate = template.Must(template.New("markdown-page").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{.Project}} / {{.Artifact}}</title>
  <style>
    :root { color-scheme: light; font: 16px/1.65 Inter, ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; color: #172235; background: #f4f6fb; }
    * { box-sizing: border-box; }
    html, body { width: 100%; min-height: 100%; margin: 0; }
    body { min-height: 100vh; display: flex; flex-direction: column; background: radial-gradient(ellipse at 8% 0, #e8eeff 0, transparent 32rem), #f4f6fb; }
    a { color: #315ac1; overflow-wrap: anywhere; }
    a:focus-visible, button:focus-visible, summary:focus-visible { outline: 3px solid #8ba7ff; outline-offset: 3px; border-radius: 5px; }
    .page-shell { width: min(100%, 920px); flex: 1; margin: 0 auto; padding: 30px 26px 64px; }
    .site-header { position: sticky; top: 0; z-index: 10; display: flex; min-height: 68px; align-items: center; justify-content: space-between; gap: 14px 24px; padding: 12px 24px; border-bottom: 1px solid #dfe5ef; background: #fff; box-shadow: 0 3px 14px #263c630c; }
    .brand { display: inline-flex; align-items: center; gap: 9px; color: #1b2940; font-size: .95rem; font-weight: 760; letter-spacing: -.025em; text-decoration: none; }
    .brand-mark { display: grid; width: 32px; height: 32px; place-items: center; border-radius: 10px; background: linear-gradient(145deg, #3769e8, #2349b4); box-shadow: 0 4px 11px #345bc533; color: #fff; font-size: .84rem; font-weight: 800; }
    .preview-label { flex: none; padding: 6px 9px; border: 1px solid #e1e8f5; border-radius: 999px; background: #f7f9fd; color: #6d7b92; font-size: .7rem; font-weight: 700; letter-spacing: .04em; text-transform: uppercase; }
    .document-card { overflow: hidden; border: 1px solid #e1e7f0; border-radius: 20px; background: #fff; box-shadow: 0 12px 38px #263c6312; }
    .document-header { padding: 34px 42px 29px; border-bottom: 1px solid #edf0f5; background: linear-gradient(135deg, #fbfcff, #fff 68%); }
    .breadcrumbs { display: flex; min-width: 0; flex: 1; align-items: center; justify-content: center; flex-wrap: wrap; gap: 9px; margin: 0; color: #8993a5; font-size: .83rem; }
    .breadcrumbs a { color: #53627b; text-decoration: none; }
    .breadcrumbs a:hover { color: #315ac1; }
    .breadcrumbs [aria-current="page"] { max-width: min(28vw, 280px); overflow: hidden; color: #27364d; font-weight: 700; text-overflow: ellipsis; white-space: nowrap; }
    .document-kind { display: inline-flex; align-items: center; gap: 7px; margin: 0 0 12px; padding: 5px 9px; border: 1px solid #dfe7fb; border-radius: 999px; background: #f2f5ff; color: #4563b3; font-size: .7rem; font-weight: 750; letter-spacing: .06em; text-transform: uppercase; }
    .document-kind::before { width: 6px; height: 6px; border-radius: 50%; background: #5978d3; content: ""; }
    .document-header h1 { margin: 0; color: #18243a; font-size: clamp(2rem, 5vw, 3rem); font-weight: 730; letter-spacing: -.055em; line-height: 1.1; overflow-wrap: anywhere; }
    .document-header p:last-child { margin: 10px 0 0; color: #758198; font-size: .93rem; }
    .prose { max-width: 78ch; margin: 0 auto; padding: 35px 42px 45px; color: #2e3b50; overflow-wrap: anywhere; }
    .prose h1, .prose h2, .prose h3, .prose h4, .prose h5, .prose h6 { color: #1c2940; font-weight: 700; letter-spacing: -.035em; line-height: 1.28; }
    .prose h1 { margin: 1.8em 0 .65em; font-size: 2rem; }
    .prose h2 { margin: 1.65em 0 .55em; font-size: 1.55rem; }
    .prose h3 { margin: 1.45em 0 .5em; font-size: 1.25rem; }
    .prose h1:first-child, .prose h2:first-child, .prose h3:first-child { margin-top: 0; }
    .prose p, .prose ul, .prose ol { margin: 0 0 1.05em; }
    .prose li + li { margin-top: .35em; }
    .prose img { max-width: 100%; border-radius: 12px; }
    .prose table { display: block; max-width: 100%; border-collapse: collapse; overflow: auto; font-size: .9rem; }
    .prose th, .prose td { padding: .65rem .8rem; border: 1px solid #e1e7f0; text-align: left; }
    .prose th { background: #f5f7fb; color: #33435c; font-weight: 700; }
    .prose tr:nth-child(even) td { background: #fafbfe; }
    .prose blockquote { margin: 1.4rem 0; padding: .2rem 0 .2rem 1rem; border-left: 3px solid #6a86d6; color: #63718a; }
    .prose blockquote > :last-child { margin-bottom: 0; }
    .prose pre { margin: 1.35rem 0; padding: 1.1rem 1.2rem; border: 1px solid #2d3c58; border-radius: 12px; background: #18243a; color: #e7edfa; overflow: auto; }
    pre code { background: none; padding: 0; }
    .prose pre code { color: inherit; }
    .prose .mermaid-diagram { max-width: 100%; margin: 1.35rem 0; overflow-x: auto; text-align: center; }
    .prose .mermaid-diagram svg { max-width: 100%; height: auto; }
    .prose .mermaid-fallback { margin: 1.1rem 0 -.9rem; color: #8a5a12; font-size: .88rem; }
    .prose .plantuml-diagram { max-width: 100%; margin: 1.35rem 0; overflow: hidden; border: 1px solid #e1e7f0; border-radius: 12px; background: #fff; }
    .prose .plantuml-diagram img { display: block; max-width: 100%; height: auto; margin: 0 auto; }
    .plantuml-renderer-pending { position: fixed !important; top: 0 !important; left: -10000px !important; width: min(920px, 100vw) !important; height: 600px !important; visibility: hidden !important; overflow: hidden !important; border: 0 !important; }
    .plantuml-renderer-pending iframe { display: block; width: 100%; height: 100%; border: 0; }
    .prose .plantuml-fallback { margin: 1.1rem 0 -.9rem; color: #8a5a12; font-size: .88rem; }
    .prose code { font-family: ui-monospace, SFMono-Regular, Consolas, monospace; font-size: .88em; }
    .prose :not(pre) > code { padding: .15rem .35rem; border: 1px solid #e5eaf2; border-radius: 5px; background: #f4f6fa; color: #425477; }
    .prose hr { height: 1px; margin: 2rem 0; border: 0; background: #e6eaf1; }
    .source-panel { margin: 0 42px 36px; padding-top: 18px; border-top: 1px solid #e9edf4; }
    .source-panel summary { display: flex; align-items: center; justify-content: space-between; gap: 1rem; color: #35455f; cursor: pointer; font-size: .88rem; font-weight: 700; list-style-position: inside; }
    .source-panel summary::marker { color: #5874c8; }
    .source-panel[open] summary { margin-bottom: 12px; }
    .source-toolbar { display: flex; align-items: center; justify-content: space-between; gap: 1rem; color: #7a879b; font-size: .78rem; }
    button { padding: 8px 12px; border: 1px solid #dce5fa; border-radius: 9px; background: #f6f8ff; color: #3659b4; cursor: pointer; font: inherit; font-size: .78rem; font-weight: 700; line-height: 1.35; }
    button:hover { border-color: #b7c7f3; background: #edf2ff; }
    textarea { display: block; width: 100%; min-height: 18rem; margin-top: 12px; padding: 14px; resize: vertical; border: 1px solid #dfe5ef; border-radius: 11px; background: #f8f9fc; color: #2c3a50; font: .84rem/1.6 ui-monospace, SFMono-Regular, Consolas, monospace; }
    .site-footer { margin-top: 24px; color: #8993a5; font-size: .77rem; text-align: center; }
    @media (max-width: 640px) {
      .page-shell { padding: 21px 15px 38px; }
      .site-header { min-height: 0; flex-wrap: wrap; padding: 11px 14px; }
      .breadcrumbs { order: 3; width: 100%; justify-content: flex-start; }
      .breadcrumbs [aria-current="page"] { max-width: 48vw; }
      .preview-label { margin-left: auto; }
      .document-header { padding: 24px 22px 21px; }
      .prose { padding: 26px 22px 32px; }
      .source-panel { margin: 0 22px 25px; }
      .prose pre { margin-right: -8px; margin-left: -8px; }
    }
    @media (prefers-reduced-motion: reduce) { *, *::before, *::after { scroll-behavior: auto !important; transition-duration: .01ms !important; } }
  </style>
</head>
<body>
  <header class="site-header">
    <a class="brand" href="/"><span class="brand-mark" aria-hidden="true">A</span>AI Drop</a>
    <nav class="breadcrumbs" aria-label="Breadcrumb">
      <a href="/">Home</a><span aria-hidden="true">/</span>
      <a href="/p/{{.Project}}/">{{.Project}}</a><span aria-hidden="true">/</span>
      <span aria-current="page">{{.Artifact}}</span>
    </nav>
    <span class="preview-label">Markdown preview</span>
  </header>
  <div class="page-shell">
    <main class="document-card">
      <header class="document-header">
        <p class="document-kind">Markdown document</p>
        <h1>{{.Artifact}}</h1>
        <p>Published in <a href="/p/{{.Project}}/">{{.Project}}</a></p>
      </header>
      <article class="prose" aria-label="Rendered Markdown">{{.RenderedHTML}}</article>
      {{if .CoordinateManifest}}
      <p id="markdown-selection-status" role="status" aria-live="polite" hidden></p>
      <button id="markdown-open-source-selection" type="button" hidden>Open original source</button>
      {{end}}
      <details class="source-panel">
        <summary>View original Markdown source</summary>
        <div class="source-toolbar"><span>The exact uploaded source</span><button id="copy-source" type="button">Copy source</button></div>
        <textarea id="markdown-source" aria-label="Original Markdown source" readonly spellcheck="false"></textarea>
        <input id="markdown-source-data" type="hidden" value="{{.SourceBase64}}">
      </details>
    </main>
    <footer class="site-footer">AI Drop · Readable project documents</footer>
  </div>
  <script>
    (() => {
      const encoded = document.getElementById("markdown-source-data").value;
      const bytes = Uint8Array.from(atob(encoded), character => character.charCodeAt(0));
      const source = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes);
      const textarea = document.getElementById("markdown-source");
      textarea.value = source;
      document.getElementById("copy-source").addEventListener("click", async () => {
        textarea.focus();
        textarea.select();
        if (navigator.clipboard && window.isSecureContext) {
          try {
            await navigator.clipboard.writeText(source);
            return;
          } catch (_) {}
        }
        document.execCommand("copy");
      });
    })();
  </script>
  {{if .HasMermaid}}
  <script src="/assets/mermaid.tiny.min.js" defer></script>
  <script>
    document.addEventListener("DOMContentLoaded", async () => {
      const showFallback = pre => {
        const notice = document.createElement("p");
        notice.className = "mermaid-fallback";
        notice.textContent = "Diagram preview unavailable; Mermaid source is shown below.";
        pre.parentNode.insertBefore(notice, pre);
      };
      const blocks = document.querySelectorAll(".prose pre > code.language-mermaid");
      if (!window.mermaid) {
        blocks.forEach(code => showFallback(code.parentElement));
        return;
      }
      window.mermaid.initialize({
        startOnLoad: false,
        securityLevel: "strict",
        secure: ["secure", "securityLevel", "startOnLoad", "maxTextSize", "maxEdges", "suppressErrorRendering"],
        theme: "neutral",
        maxTextSize: 50000,
        maxEdges: 500,
        suppressErrorRendering: true
      });
      for (const [index, code] of blocks.entries()) {
        const pre = code.parentElement;
        try {
          const source = code.textContent;
          const parsed = await window.mermaid.parse(source, { suppressErrors: true });
          if (!parsed) {
            showFallback(pre);
            continue;
          }
          const rendered = await window.mermaid.render("aidrop-mermaid-" + index, source);
          const diagram = document.createElement("div");
          diagram.className = "mermaid-diagram";
          diagram.setAttribute("role", "img");
          diagram.setAttribute("aria-label", "Mermaid diagram");
          diagram.innerHTML = rendered.svg;
          pre.replaceWith(diagram);
        } catch (_) {
          showFallback(pre);
        }
      }
    }, { once: true });
  </script>
  {{end}}
  {{if .HasPlantUML}}
  <script>
    (() => {
      const queue = [];
      let renderer = null;
      let active = null;
      let nextRequestId = 1;
      const showFallback = pre => {
        const notice = document.createElement("p");
        notice.className = "plantuml-fallback";
        notice.textContent = "PlantUML preview unavailable; source is shown below.";
        pre.parentNode.insertBefore(notice, pre);
      };
      const fallback = item => {
        if (item.pre.isConnected) showFallback(item.pre);
      };
      const clearRenderer = () => {
        if (!renderer) return;
        clearTimeout(renderer.timeout);
        renderer.wrapper.remove();
        renderer = null;
      };
      const failRenderer = () => {
        if (active) {
          clearTimeout(active.timeout);
          if (active.imageURL) URL.revokeObjectURL(active.imageURL);
          if (active.outputWrapper) active.outputWrapper.remove();
          fallback(active.item);
        }
        active = null;
        queue.splice(0).forEach(fallback);
        clearRenderer();
      };
      const safeSVG = source => {
        if (typeof source !== "string" || source.length > 1000000) return null;
        const parsed = new DOMParser().parseFromString(source, "image/svg+xml");
        const svg = parsed.documentElement;
        if (parsed.querySelector("parsererror") || svg.localName !== "svg" || svg.namespaceURI !== "http://www.w3.org/2000/svg") return null;
        svg.querySelectorAll("script, foreignObject, iframe, object, embed, audio, video, feImage, animate, animateMotion, animateTransform, set").forEach(element => element.remove());
        const elements = [svg, ...svg.querySelectorAll("*")];
        const safeImageData = /^data:image\/(?:png|gif|jpe?g|webp);base64,/i;
        const unsafeCSSURL = value => {
          const safeFragmentsRemoved = value.replace(/url\(\s*(['"]?)#[A-Za-z0-9_.:-]+\1\s*\)/gi, "");
          return /url\s*\(|@import/i.test(safeFragmentsRemoved);
        };
        for (const element of elements) {
          if (element.namespaceURI !== "http://www.w3.org/2000/svg") {
            element.remove();
            continue;
          }
          for (const attribute of [...element.attributes]) {
            const name = attribute.localName.toLowerCase();
            const value = attribute.value.trim();
            if (name.startsWith("on") || name === "srcdoc" || name === "base") {
              element.removeAttributeNode(attribute);
            } else if ((name === "href" || name === "src") && value && !value.startsWith("#") && !safeImageData.test(value)) {
              element.removeAttributeNode(attribute);
            } else if (unsafeCSSURL(value)) {
              element.removeAttributeNode(attribute);
            }
          }
          if (element.localName === "style" && unsafeCSSURL(element.textContent || "")) element.remove();
        }
        return new Blob([new XMLSerializer().serializeToString(svg)], {type:"image/svg+xml"});
      };
      const pump = () => {
        if (!renderer?.ready || active) return;
        if (queue.length === 0) {
          clearRenderer();
          return;
        }
        const item = queue.shift();
        const requestId = nextRequestId++;
        active = {item, requestId};
        active.timeout = window.setTimeout(failRenderer, 30000);
        renderer.frame.contentWindow.postMessage({type:"aidrop-plantuml-render", requestId, source:item.source}, "*");
      };
      const finishActive = requestId => {
        if (!active || (requestId !== undefined && active.requestId !== requestId)) return;
        clearTimeout(active.timeout);
        active = null;
        pump();
      };
      const receiveRendered = data => {
        if (!active || data.requestId !== active.requestId) return;
        const width = Number(data.width);
        const height = Number(data.height);
        let blob = null;
        try {
          blob = safeSVG(data.svg);
        } catch (_) {}
        if (!Number.isFinite(width) || !Number.isFinite(height) || width < 1 || height < 1 || width > 100000 || height > 100000 || !blob) {
          fallback(active.item);
          finishActive();
          return;
        }
        const item = active.item;
        const imageURL = URL.createObjectURL(blob);
        const wrapper = document.createElement("div");
        wrapper.className = "plantuml-diagram";
        const image = document.createElement("img");
        image.alt = "PlantUML diagram";
        image.setAttribute("role", "img");
        image.style.width = Math.min(920, Math.max(400, width)) + "px";
        active.imageURL = imageURL;
        active.outputWrapper = wrapper;
        image.addEventListener("load", () => {
          URL.revokeObjectURL(imageURL);
          if (!active || active.requestId !== data.requestId) {
            wrapper.remove();
            return;
          }
          item.pre.remove();
          finishActive(data.requestId);
        }, {once:true});
        image.addEventListener("error", () => {
          URL.revokeObjectURL(imageURL);
          wrapper.remove();
          if (!active || active.requestId !== data.requestId) return;
          fallback(item);
          finishActive(data.requestId);
        }, {once:true});
        image.src = imageURL;
        wrapper.append(image);
        item.pre.parentNode.insertBefore(wrapper, item.pre);
      };
      window.addEventListener("message", event => {
        if (!renderer || event.source !== renderer.frame.contentWindow || !event.data) return;
        if (event.data.type === "aidrop-plantuml-ready") {
          renderer.ready = true;
          clearTimeout(renderer.timeout);
          pump();
          return;
        }
        if (event.data.type === "aidrop-plantuml-error") {
          if (active && event.data.requestId === active.requestId) {
            fallback(active.item);
            finishActive(active.requestId);
          } else if (typeof event.data.requestId !== "number") {
            failRenderer();
          }
          return;
        }
        if (event.data.type === "aidrop-plantuml-rendered") receiveRendered(event.data);
      });
      document.querySelectorAll(".prose pre > code.language-plantuml, .prose pre > code.language-puml").forEach(code => {
        const pre = code.parentElement;
        const source = code.textContent || "";
        if (source.length > 50000) {
          showFallback(pre);
          return;
        }
        queue.push({pre, source});
      });
      if (queue.length) {
        const wrapper = document.createElement("div");
        wrapper.className = "plantuml-renderer-pending";
        const frame = document.createElement("iframe");
        frame.setAttribute("sandbox", "allow-scripts");
        frame.setAttribute("title", "PlantUML renderer");
        frame.setAttribute("referrerpolicy", "no-referrer");
        wrapper.append(frame);
        document.body.append(wrapper);
        renderer = {frame, wrapper, ready:false};
        renderer.timeout = window.setTimeout(failRenderer, 30000);
        frame.src = "/assets/plantuml-frame.html?v=10";
      }
    })();
  </script>
  {{end}}
  {{if .CoordinateManifest}}
  <script type="application/json" id="markdown-coordinate-manifest">{{.CoordinateManifest}}</script>
  <script type="module">
    import {bindMarkdownSelections} from "/assets/markdown-selection.mjs";
    (() => {
      const manifest = JSON.parse(document.getElementById("markdown-coordinate-manifest").textContent);
      const sourceData = document.getElementById("markdown-source-data").value;
      const sourceBytes = Uint8Array.from(atob(sourceData), character => character.charCodeAt(0));
      const adapter = bindMarkdownSelections(document.querySelector(".prose"), document.getElementById("markdown-source"), sourceBytes, manifest);
      const status = document.getElementById("markdown-selection-status");
      const openSource = document.getElementById("markdown-open-source-selection");
      const source = document.getElementById("markdown-source");
      const article = document.querySelector(".prose");
      const selectionToken = /^#aidrop-review-selection-([a-f0-9]{32})$/.exec(location.hash)?.[1];
      let pendingSourceRange;
      let gesture = "";
      let selectionPort = null;
      if (selectionToken && window.parent !== window) {
        // The frame's WindowProxy survives navigation. Give each visit to this
        // document its own port, including a return through session history.
        window.addEventListener("pageshow", () => {
          const {port1, port2} = new MessageChannel();
          selectionPort = port1;
          port1.onmessage = ({data}) => {
            if (selectionPort === port1 && data.type === "confirm") {
              port1.postMessage({type:"confirmed", id:data.id});
            }
          };
          window.parent.postMessage({type:"aidrop-review-selection-ready", selectionToken}, "*", [port2]);
        });
        window.addEventListener("pagehide", () => {
          const port = selectionPort;
          selectionPort = null;
          gesture = "";
          port?.postMessage({type:"departed"});
        });
      }
      const post = message => selectionPort?.postMessage(message);
      const send = (anchor, terminal = false) => {
        post({type:"aidrop-review-selection", anchor, terminal});
      };
      const showFallback = (result, terminal = false) => {
        if (!result.reason) return;
        if (terminal || (result.reason !== "empty_selection" && result.reason !== "outside_preview")) {
          post({type:"aidrop-review-selection-unavailable", reason:result.reason});
        }
        if (result.reason === "empty_selection") return;
        pendingSourceRange = result.source_range;
        status.textContent = result.next === "source_pane"
          ? "Rendered selection unavailable (" + result.reason + "). Open the original source or comment on this revision."
          : "Source selection unavailable (" + result.reason + "). Comment on this revision.";
        status.hidden = false;
        openSource.hidden = result.next !== "source_pane";
      };
      const rendered = terminal => {
        const selection = window.getSelection();
        if (!selection || selection.rangeCount !== 1) {
          if (terminal) showFallback({reason:"empty_selection", next:"source_pane"}, true);
          return;
        }
        const result = adapter.captureRendered(selection.getRangeAt(0));
        if (result.selection) {
          if (new TextEncoder().encode(result.selection.quote).length > 1500) {
            showFallback({reason:"selection_too_large", next:"source_pane"}, terminal);
            return;
          }
          status.hidden = true;
          openSource.hidden = true;
          send({type:"markdown_rendered", markdown_rendered:result.selection}, terminal);
        } else {
          showFallback(result, terminal);
        }
      };
      const captureSource = terminal => {
        const result = adapter.captureSource();
        if (result.selection) {
          if (new TextEncoder().encode(result.selection.quote).length > 1500) {
            showFallback({reason:"selection_too_large", next:"revision_only"}, terminal);
            return;
          }
          status.hidden = true;
          openSource.hidden = true;
          send({type:"markdown_source", markdown_source:result.selection}, terminal);
        } else {
          showFallback(result, terminal);
        }
      };
      const begin = surface => {
        gesture = surface;
        post({type:"aidrop-review-selection-begin"});
      };
      const complete = () => {
        const surface = gesture;
        gesture = "";
        if (surface === "rendered") rendered(true);
        else if (surface === "source") captureSource(true);
      };
      article.addEventListener("mousedown", () => begin("rendered"));
      source.addEventListener("mousedown", () => begin("source"));
      article.addEventListener("touchstart", () => begin("rendered"), {passive:true});
      source.addEventListener("touchstart", () => begin("source"), {passive:true});
      for (const [element, surface] of [[article, "rendered"], [source, "source"]]) {
        element.addEventListener("keydown", event => {
          const rangeKey = ["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown", "Home", "End", "PageUp", "PageDown"].includes(event.key);
          if ((event.shiftKey && rangeKey) || ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "a")) begin(surface);
        });
        element.addEventListener("keyup", complete);
      }
      document.addEventListener("mouseup", complete);
      document.addEventListener("touchend", complete);
      document.addEventListener("touchcancel", () => {
        if (gesture) {
          gesture = "";
          showFallback({reason:"interrupted_selection", next:"source_pane"}, true);
        }
      });
      window.addEventListener("blur", () => {
        if (gesture) {
          gesture = "";
          showFallback({reason:"interrupted_selection", next:"source_pane"}, true);
        }
      });
      document.addEventListener("selectionchange", () => {
        if (!gesture && document.activeElement !== source) rendered(true);
      });
      source.addEventListener("select", () => {
        if (!gesture) captureSource(true);
      });
      openSource.addEventListener("click", () => {
        adapter.openSource(pendingSourceRange);
        status.hidden = true;
        openSource.hidden = true;
      });
      document.addEventListener("click", event => {
        if (window.parent === window) return;
        if (!event.isTrusted || event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
        const link = event.target instanceof Element ? event.target.closest("a[href]") : null;
        if (!link || link.hasAttribute("download") || (link.target && link.target.toLowerCase() !== "_self")) return;
        try {
          const current = new URL(document.location.href);
          const destination = new URL(link.href, current);
          if (destination.origin !== current.origin || !destination.pathname.startsWith("/p/")) return;
          event.preventDefault();
          window.parent.postMessage({type:"aidrop-review-navigation", href:destination.href}, "*");
        } catch (_) {}
      });
    })();
  </script>
  {{end}}
</body>
</html>
`))

// RenderPage turns Markdown into a service-owned page. Goldmark's safe HTML
// renderer omits raw HTML and potentially dangerous link destinations by default.
// The only trusted HTML passed to the template is output from that renderer.
func RenderPage(project, artifact string, source []byte) ([]byte, bool, error) {
	return renderPage(project, artifact, source, "")
}

// RenderReviewPage adds the versioned coordinate manifest used by the shared
// review shell. The manifest contains only service-generated text and ranges.
func RenderReviewPage(project, artifact string, source []byte, revision RevisionRef) ([]byte, bool, error) {
	projection, err := BuildProjection(revision, source)
	if err != nil {
		return nil, false, err
	}
	manifest, err := json.Marshal(projection.Manifest())
	if err != nil {
		return nil, false, err
	}
	return renderPage(project, artifact, source, template.JS(manifest))
}

func renderPage(project, artifact string, source []byte, coordinateManifest template.JS) ([]byte, bool, error) {
	var rendered bytes.Buffer
	if err := markdown().Convert(source, &rendered); err != nil {
		return nil, false, err
	}
	hasMermaid := bytes.Contains(rendered.Bytes(), []byte(`<code class="language-mermaid">`))
	hasPlantUML := bytes.Contains(rendered.Bytes(), []byte(`<code class="language-plantuml">`)) || bytes.Contains(rendered.Bytes(), []byte(`<code class="language-puml">`))
	data := pageData{
		Project:            project,
		Artifact:           artifact,
		RenderedHTML:       template.HTML(rendered.String()),
		SourceBase64:       base64.StdEncoding.EncodeToString(source),
		CoordinateManifest: coordinateManifest,
		HasMermaid:         hasMermaid,
		HasPlantUML:        hasPlantUML,
	}
	var page bytes.Buffer
	if err := pageTemplate.Execute(&page, data); err != nil {
		return nil, false, err
	}
	return page.Bytes(), hasPlantUML, nil
}

func markdown() goldmark.Markdown {
	return goldmark.New(goldmark.WithExtensions(extension.GFM))
}
