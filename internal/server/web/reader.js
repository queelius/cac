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

  // Pane output and workspace files are untrusted text, and marked passes raw HTML through by
  // design. Neutralize it at the token level before rendering: raw HTML is shown as literal text,
  // links may only use http(s)/mailto or point at an anchor, and images may only load through
  // this server's own /api/file route.
  function urlScheme(href) {
    // Browsers ignore tabs, newlines and leading control characters when they resolve a scheme.
    const compact = String(href || '').replace(/[\u0000-\u0020\u007f-\u009f]/g, '');
    const m = /^([a-z][a-z0-9+.-]*):/i.exec(compact);
    return m ? m[1].toLowerCase() : '';
  }

  function isSafeLink(href) {
    const scheme = urlScheme(href);
    if (scheme) return scheme === 'http' || scheme === 'https' || scheme === 'mailto';
    return String(href || '').trim().startsWith('#');
  }

  function isLocalFileImage(href) {
    return /^\/api\/file\?path=[^\s"'<>]+$/.test(String(href || ''));
  }

  function neutralizeToken(token) {
    if (!token || typeof token !== 'object') return;
    if (token.type === 'html') {
      token.text = escHTML(token.text != null ? token.text : token.raw);
    } else if (token.type === 'link') {
      if (!isSafeLink(token.href)) token.href = '#';
    } else if (token.type === 'image') {
      if (!isLocalFileImage(token.href)) {
        token.type = 'text';
        token.text = escHTML(token.raw);
        delete token.tokens;
      }
    }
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

  function renderReaderHTML(rawText, opts = {}) {
    const katex = opts.katex || (typeof window !== 'undefined' ? window.katex : null);
    const marked = opts.marked || (typeof window !== 'undefined' ? window.marked : null);
    const tokenQuery = opts.tokenQuery || '';

    let text = String(rawText || '').replace(/\r\n/g, '\n');

    // Step 1: Protect fenced code blocks & inline code spans so math inside code stays raw.
    const codeTokens = [];
    const stashCode = (m) => {
      const idx = codeTokens.length;
      codeTokens.push(m);
      return `@@CACCODE${idx}@@`;
    };
    text = text.replace(/(^|\n)[ \t]{0,3}(`{3,}|~{3,})[^\n]*\n[\s\S]*?\n[ \t]{0,3}\2[ \t]*(?=\n|$)/g, stashCode);
    text = text.replace(/(`+)([^\n`]+?)\1/g, stashCode);

    // Step 2: Stash :cac: directives and rendered math HTML before Markdown parsing.
    const htmlTokens = [];
    const stashHTML = (html, isBlock) => {
      const idx = htmlTokens.length;
      htmlTokens.push({ html, isBlock });
      return isBlock ? `\n\n@@CACHTML${idx}@@\n\n` : `@@CACHTML${idx}@@`;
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
    text = text.replace(/@@CACCODE(\d+)@@/g, (_, idx) => codeTokens[Number(idx)]);

    // Step 4: Parse Markdown.
    let html = (marked && typeof marked.parse === 'function')
      ? marked.parse(text, { gfm: true, breaks: true, walkTokens: neutralizeToken })
      : `<pre>${escHTML(text)}</pre>`;

    // Step 5: Restore rendered KaTeX & :cac: HTML tokens cleanly.
    html = html.replace(/<p>\s*@@CACHTML(\d+)@@\s*<\/p>/g, (_, idx) => htmlTokens[Number(idx)].html);
    html = html.replace(/@@CACHTML(\d+)@@/g, (_, idx) => htmlTokens[Number(idx)].html);

    if (imgPaths.length > 0) {
      html += `<hr style="border-color:var(--border);margin:16px 0;" /><div style="font-size:11px;color:var(--muted);margin-bottom:6px;">Detected images in output:</div>`;
      html += imgPaths.map((p) =>
        `<div style="margin-bottom:10px;"><div style="font-family:var(--mono);font-size:11px;color:var(--muted);">${escHTML(p)}</div><img class="cac-inline-img" src="/api/file?path=${encodeURIComponent(p)}${tokenQuery}" onclick="window.open(this.src,'_blank')" /></div>`
      ).join('');
    }

    return html;
  }

  return { renderReaderHTML, normalizeMathExpr, isEllipsisOnly, isSafeLink, isLocalFileImage };
});
