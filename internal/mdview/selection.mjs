// Bind the manifest to the service-owned preview after initial rendering.
// These are candidates for the Go validator. Browser state carries no
// provenance or authority to submit feedback.
export function bindMarkdownSelections(article, textarea, originalBytes, manifest) {
  const blockSelector = 'p:not(.mermaid-fallback, .plantuml-fallback), h1, h2, h3, h4, h5, h6';
  const diagramSelector = '.mermaid-diagram, .plantuml-diagram, pre';
  const diagramKind = element => {
    if (element.matches('.mermaid-diagram, pre:has(> code.language-mermaid)')) return 'mermaid';
    if (element.matches('.plantuml-diagram, pre:has(> code:is(.language-plantuml, .language-puml))')) return 'plantuml';
    return '';
  };
  const decode = bytes => new TextDecoder('utf-8', { fatal: true, ignoreBOM: true }).decode(bytes);
  const original = decode(originalBytes);
  const paneText = text => text.replace(/\r\n?/g, '\n');
  const blocks = new Map();
  const elements = [...article.children].filter(element => element.matches(blockSelector));
  const aligned = elements.length === manifest.blocks.length &&
    elements.every((element, index) => element.localName === manifest.blocks[index].tag);
  if (aligned) elements.forEach((element, index) => blocks.set(element, index));
  const diagrams = new Map();
  const diagramElements = [...article.querySelectorAll(diagramSelector)].filter(diagramKind);
  const fences = manifest.diagram_fences ?? [];
  if (diagramElements.length === fences.length &&
      diagramElements.every((element, index) => diagramKind(element) === fences[index].kind)) {
    diagramElements.forEach((element, index) => diagrams.set(element, fences[index].range));
  }

  const changed = new WeakSet();
  let observing = true;
  const owner = node => {
    let element = node.nodeType === Node.ELEMENT_NODE ? node : node.parentElement;
    while (element && element.parentElement !== article) element = element.parentElement;
    return element;
  };
  const mutations = records => {
    for (const record of records) {
      if (record.target === article) {
        if (record.type === 'attributes') changed.add(article);
        for (const node of record.removedNodes) changed.add(node);
      } else {
        const block = owner(record.target);
        if (block) changed.add(block);
      }
    }
  };
  const observer = new MutationObserver(mutations);
  observer.observe(article, { childList: true, subtree: true, characterData: true, attributes: true });

  const toSource = (reason, range) => ({
    reason,
    next: 'source_pane',
    ...(range && range.end_byte > range.start_byte ? { source_range: range } : {}),
  });
  const diagramFallback = element => {
    if (!observing) return toSource('dynamic_selection');
    mutations(observer.takeRecords());
    const diagram = element.closest(diagramSelector);
    if (!diagram || !article.contains(diagram) || !diagramKind(diagram)) return toSource('outside_preview');
    const range = changed.has(owner(diagram)) || changed.has(article) ? undefined : diagrams.get(diagram);
    return toSource('rendered_diagram', range);
  };
  const captureRendered = range => {
    if (!observing) return toSource('dynamic_selection');
    mutations(observer.takeRecords());
    if (!range || range.collapsed) return toSource('empty_selection');
    if (!article.isConnected || !article.contains(range.startContainer) || !article.contains(range.endContainer)) {
      return toSource('outside_preview');
    }
    const start = owner(range.startContainer);
    const end = owner(range.endContainer);
    if (!start || start !== end) return toSource('multi_block');
    const element = range.startContainer.nodeType === Node.ELEMENT_NODE
      ? range.startContainer : range.startContainer.parentElement;
    if (diagramKind(element.closest(diagramSelector) ?? start)) return diagramFallback(element);
    if (changed.has(start) || changed.has(article)) return toSource('dynamic_selection');
    if (start.matches('table')) return toSource('unsupported_table');
    if (start.matches('ul, ol')) return toSource('unsupported_list');
    if (start.matches('pre')) return toSource('unsupported_code_block');
    if (manifest.reason) return toSource(manifest.reason);
    if (!aligned) return toSource('ambiguous_match');
    const index = blocks.get(start);
    if (index === undefined) {
      return toSource(start.matches(blockSelector) ? 'dynamic_selection' : 'unsupported_block');
    }
    const block = manifest.blocks[index];
    if (block.reason) return toSource(block.reason);
    if (start.textContent !== block.text) return toSource('dynamic_selection');

    const before = article.ownerDocument.createRange();
    before.selectNodeContents(start);
    before.setEnd(range.startContainer, range.startOffset);
    const startUTF16 = before.toString().length;
    before.setEnd(range.endContainer, range.endOffset);
    const endUTF16 = before.toString().length;
    const quote = range.toString();
    if (!quote || block.text.slice(startUTF16, endUTF16) !== quote) return toSource('quote_mismatch');
    return { selection: {
      version: manifest.version, origin: manifest.origin, block: index + 1,
      start_utf16: startUTF16, end_utf16: endUTF16, quote,
    } };
  };

  const captureSource = () => {
    const { selectionStart, selectionEnd, value } = textarea;
    if (value !== paneText(original)) return { reason: 'source_pane_changed', next: 'revision_only' };
    if (selectionStart === selectionEnd) return { reason: 'empty_selection', next: 'revision_only' };
    const start = originalOffset(original, selectionStart);
    const end = originalOffset(original, selectionEnd);
    if (start === undefined || end === undefined) return { reason: 'split_token', next: 'revision_only' };
    const encode = new TextEncoder();
    const quote = original.slice(start, end);
    const startByte = encode.encode(original.slice(0, start)).length;
    return { selection: {
      version: manifest.source_version, origin: manifest.origin, quote,
      start_byte: startByte, end_byte: startByte + encode.encode(quote).length,
    } };
  };

  const openSource = range => {
    const panel = textarea.closest('details');
    if (panel) panel.open = true;
    textarea.focus();
    if (range && textarea.value === paneText(original)) {
      const start = paneText(decode(originalBytes.subarray(0, range.start_byte))).length;
      const end = paneText(decode(originalBytes.subarray(0, range.end_byte))).length;
      textarea.setSelectionRange(start, end);
    }
  };

  return {
    captureRendered, captureSource, diagramFallback, openSource,
    revisionFallback: () => ({ kind: 'revision_only', origin: manifest.origin }),
    disconnect: () => {
      observing = false;
      observer.disconnect();
    },
  };
}

// A textarea has one LF for each CRLF/CR. A supplementary scalar occupies
// two UTF-16 code units in both strings, with no selectable byte boundary
// between its surrogate halves.
function originalOffset(source, paneOffset) {
  let raw = 0;
  let pane = 0;
  while (pane < paneOffset && raw < source.length) {
    if (source.startsWith('\r\n', raw)) {
      raw += 2;
      pane++;
    } else {
      const width = source.codePointAt(raw) > 0xffff ? 2 : 1;
      raw += width;
      pane += width;
    }
  }
  return pane === paneOffset ? raw : undefined;
}
