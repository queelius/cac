// cac Reader renderer: protects code & multi-line/wrapped LaTeX math BEFORE Markdown parsing,
// renders LaTeX directly with KaTeX (so marked never inserts <br> or <em> inside equations),
// and handles :cac:img / :cac:note directives and detected local image paths.
(function (root, factory) {
  const api = factory();
  if (typeof module === 'object' && module.exports) {
    module.exports = api;
  } else {
    root.cacRenderReader = api.renderReaderHTML;
  }
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
  function escHTML(s) {
    return String(s || '').replace(/[&<>"']/g, (c) => ({
      '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
    }[c]));
  }

  function isEllipsisOnly(expr) {
    const t = expr.trim();
    return t === '' || /^[.…\s]+$/.test(t);
  }

  // Clean tmux/TUI line-wrapping artifacts inside extracted display math while preserving
  // real LaTeX linebreaks (\\) and environments (\begin{aligned}...\end{aligned}).
  function normalizeMathExpr(expr, displayMode) {
    let lines = expr.replace(/\r\n/g, '\n').split('\n').map((l) => l.replace(/^\s*[│┃]\s?/, ''));
    if (!displayMode) {
      return lines.map((l) => l.trim()).filter(Boolean).join(' ');
    }
    // Strip common leading indentation while keeping newlines intact for LaTeX comments / environments.
    return lines.map((l) => l.trim()).join('\n').trim();
  }

  function renderMath(expr, displayMode, katex) {
    const normalized = normalizeMathExpr(expr, displayMode);
    if (katex && typeof katex.renderToString === 'function') {
      const html = katex.renderToString(normalized, {
        displayMode,
        throwOnError: false,
        strict: false,
        trust: false,
      });
      return displayMode ? `<div class="katex-display-wrap">${html}</div>` : html;
    }
    const delim = displayMode ? '$$' : '$';
    return displayMode
      ? `<div class="katex-display-wrap"><pre>${escHTML(delim + '\n' + normalized + '\n' + delim)}</pre></div>`
      : `<code>${escHTML(delim + normalized + delim)}</code>`;
  }

  // Extract display $$...$$ (single-line, multi-line, or tmux-wrapped), skipping escaped \$$ and ellipsis placeholders.
  function replaceDisplayDollarMath(text, onMatch) {
    let out = '';
    let i = 0;
    const n = text.length;
    while (i < n) {
      if (text[i] === '\\' && i + 1 < n && text[i + 1] === '$') {
        out += '\\$';
        i += 2;
        continue;
      }
      if (text[i] === '$' && text[i + 1] === '$') {
        let j = i + 2;
        let found = -1;
        while (j + 1 < n) {
          if (text[j] === '\\' && j + 1 < n) {
            j += 2;
            continue;
          }
          if (text[j] === '$' && text[j + 1] === '$') {
            found = j;
            break;
          }
          j++;
        }
        if (found > i + 2) {
          const expr = text.slice(i + 2, found);
          if (!isEllipsisOnly(expr)) {
            out += onMatch(expr);
            i = found + 2;
            continue;
          }
        }
      }
      out += text[i];
      i++;
    }
    return out;
  }

  // Extract inline $...$ without matching currency like "$5 and $10", escaped \$, or empty/ellipsis spans.
  function replaceInlineDollarMath(text, onMatch) {
    let out = '';
    let i = 0;
    const n = text.length;
    while (i < n) {
      if (text[i] === '\\' && i + 1 < n && text[i + 1] === '$') {
        out += '\\$';
        i += 2;
        continue;
      }
      if (text[i] === '$' && text[i + 1] !== '$' && (i === 0 || text[i - 1] !== '$')) {
        // Opening $ must not be followed by whitespace or newline
        if (i + 1 < n && !/\s/.test(text[i + 1])) {
          let j = i + 1;
          let newlines = 0;
          let found = -1;
          while (j < n) {
            if (text[j] === '\\' && j + 1 < n) {
              j += 2;
              continue;
            }
            if (text[j] === '\n') {
              newlines++;
              // Allow at most 2 soft-wrapped lines inside inline math, never across blank lines
              if (newlines > 2 || text[j + 1] === '\n') break;
            }
            if (text[j] === '$' && text[j + 1] !== '$') {
              // Closing $ must not be preceded by whitespace and must not be followed by a digit (currency)
              if (!/\s/.test(text[j - 1]) && !(j + 1 < n && /\d/.test(text[j + 1]))) {
                found = j;
              }
              break;
            }
            j++;
          }
          if (found > i + 1) {
            const expr = text.slice(i + 1, found);
            // Skip plain numbers/currency fragments or ellipsis placeholders
            if (!isEllipsisOnly(expr) && !/^\d[\d,.\s]*$/.test(expr.trim())) {
              out += onMatch(expr);
              i = found + 1;
              continue;
            }
          }
        }
      }
      out += text[i];
      i++;
    }
    return out;
  }

  // Allow only safe URL schemes in Markdown links and images.
  function safeMarkdownURL(href) {
    const s = String(href || '').trim();
    if (!s) return '';
    if (s.startsWith('#') || s.startsWith('/api/file?')) return s;
    if (/^(?:https?:|mailto:)/i.test(s)) return s;
    return '';
  }

  // CommonMark-compliant fenced code extractor (closing fence may be >= opener length).
  function stashFencedCodeBlocks(text, stashCode) {
    const lines = text.split('\n');
    const out = [];
    for (let i = 0; i < lines.length; i++) {
      const open = lines[i].match(/^[ \t]{0,3}(`{3,}|~{3,})([^\n]*)$/);
      if (open) {
        const ch = open[1][0];
        const len = open[1].length;
        if (ch === '`' && open[2].includes('`')) {
          out.push(lines[i]);
          continue;
        }
        const closeRe = new RegExp(`^[ \\t]{0,3}${ch}{${len},}[ \\t]*$`);
        let j = i + 1;
        while (j < lines.length && !closeRe.test(lines[j])) j++;
        if (j < lines.length) {
          out.push(stashCode(lines.slice(i, j + 1).join('\n')));
          i = j;
          continue;
        }
      }
      out.push(lines[i]);
    }
    return out.join('\n');
  }

  function renderReaderHTML(rawText, opts = {}) {
    const katex = opts.katex || (typeof window !== 'undefined' ? window.katex : null);
    const marked = opts.marked || (typeof window !== 'undefined' ? window.marked : null);
    const tokenQuery = opts.tokenQuery || '';

    let text = String(rawText || '').replace(/\r\n/g, '\n');

    // Choose a per-call sentinel that cannot collide with literal text in rawText.
    let nonce = 'NTX' + Math.random().toString(36).slice(2, 10);
    while (text.includes(nonce)) nonce += 'X';
    const codeTag = (i) => `@@${nonce}CODE${i}@@`;
    const htmlTag = (i) => `@@${nonce}HTML${i}@@`;

    // Step 1: Protect fenced code blocks & inline code spans so math inside code stays raw.
    const codeTokens = [];
    const stashCode = (m) => {
      const idx = codeTokens.length;
      codeTokens.push(m);
      return codeTag(idx);
    };
    text = stashFencedCodeBlocks(text, stashCode);
    text = text.replace(/(`+)([^\n`]+?)\1/g, stashCode);

    // Step 2: Stash :ntmux: directives and rendered math HTML before Markdown parsing.
    const htmlTokens = [];
    const stashHTML = (html, isBlock) => {
      const idx = htmlTokens.length;
      htmlTokens.push({ html, isBlock });
      return isBlock ? `\n\n${htmlTag(idx)}\n\n` : htmlTag(idx);
    };

    // :ntmux:img / :cac:img and :ntmux:note / :cac:note directives
    text = text.replace(/^:(?:ntmux|cac):img\s+(\/\S+)$/gm, (_, p) =>
      stashHTML(
        `<img class="cac-inline-img" src="/api/file?path=${encodeURIComponent(p)}${tokenQuery}" alt="${escHTML(p)}" title="${escHTML(p)}" onclick="window.open(this.src,'_blank')" />`,
        true
      )
    );
    text = text.replace(/^:(?:ntmux|cac):note\s+(.+)$/gm, (_, note) =>
      stashHTML(`<div class="cac-callout">${escHTML(note)}</div>`, true)
    );

    // Display math: $$...$$ (supports single-line, multi-line & tmux-wrapped equations!)
    text = replaceDisplayDollarMath(text, (expr) =>
      stashHTML(renderMath(expr, true, katex), true)
    );

    // Display math: \[...\] (supports multi-line equations!)
    text = text.replace(/\\\[([\s\S]+?)\\\]/g, (full, expr) => {
      if (isEllipsisOnly(expr)) return full;
      return stashHTML(renderMath(expr, true, katex), true);
    });

    // Inline math: \(...\)
    text = text.replace(/\\\(([\s\S]+?)\\\)/g, (full, expr) => {
      if (isEllipsisOnly(expr)) return full;
      return stashHTML(renderMath(expr, false, katex), false);
    });

    // Inline math: $...$
    text = replaceInlineDollarMath(text, (expr) =>
      stashHTML(renderMath(expr, false, katex), false)
    );

    // Detect standalone local image paths before restoring code
    const imgPaths = [...new Set((text.match(/\/(?:home|tmp|var)\/[^\s"'<>)\]]+\.(?:png|jpg|jpeg|webp|gif|svg)/gi) || []))];

    // Step 3: Restore code blocks/spans so marked formats them normally.
    const codeRe = new RegExp(`@@${nonce}CODE(\\d+)@@`, 'g');
    text = text.replace(codeRe, (m, idx) => (codeTokens[Number(idx)] !== undefined ? codeTokens[Number(idx)] : m));

    // Step 4: Parse Markdown with raw HTML escaped and unsafe URL schemes stripped (prevents XSS).
    let html;
    if (marked && typeof marked.parse === 'function') {
      const renderer = typeof marked.Renderer === 'function' ? new marked.Renderer() : {};
      renderer.html = (raw) => escHTML(typeof raw === 'string' ? raw : (raw && raw.text) || '');
      renderer.link = (href, title, linkText) => {
        const safe = safeMarkdownURL(href);
        if (!safe) return escHTML(linkText || href || '');
        const t = title ? ` title="${escHTML(title)}"` : '';
        return `<a href="${escHTML(safe)}"${t} target="_blank" rel="noopener noreferrer">${linkText}</a>`;
      };
      renderer.image = (href, title, alt) => {
        const safe = safeMarkdownURL(href);
        if (!safe) return escHTML(alt || '');
        const t = title ? ` title="${escHTML(title)}"` : '';
        return `<img class="cac-inline-img" src="${escHTML(safe)}" alt="${escHTML(alt || '')}"${t} />`;
      };
      html = marked.parse(text, { gfm: true, breaks: true, renderer });
    } else {
      html = `<pre>${escHTML(text)}</pre>`;
    }

    // Step 5: Restore rendered KaTeX & :ntmux: HTML tokens cleanly.
    const blockHtmlRe = new RegExp(`<p>\\s*@@${nonce}HTML(\\d+)@@\\s*</p>`, 'g');
    const inlineHtmlRe = new RegExp(`@@${nonce}HTML(\\d+)@@`, 'g');
    html = html.replace(blockHtmlRe, (m, idx) => (htmlTokens[Number(idx)] ? htmlTokens[Number(idx)].html : m));
    html = html.replace(inlineHtmlRe, (m, idx) => (htmlTokens[Number(idx)] ? htmlTokens[Number(idx)].html : m));

    if (imgPaths.length > 0) {
      html += `<hr style="border-color:var(--border);margin:16px 0;" /><div style="font-size:11px;color:var(--muted);margin-bottom:6px;">Detected images in output:</div>`;
      html += imgPaths.map((p) =>
        `<div style="margin-bottom:10px;"><div style="font-family:var(--mono);font-size:11px;color:var(--muted);">${escHTML(p)}</div><img class="cac-inline-img" src="/api/file?path=${encodeURIComponent(p)}${tokenQuery}" onclick="window.open(this.src,'_blank')" /></div>`
      ).join('');
    }

    return html;
  }

  return { renderReaderHTML, normalizeMathExpr, isEllipsisOnly };
});
