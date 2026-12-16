// Kilat Docs Interactive Controls & Syntax Highlighter
(() => {
  const escHtml = (s) =>
    s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');

  const KEYWORDS = {
    go: new Set([
      'package', 'import', 'func', 'return', 'if', 'else', 'for', 'range', 'switch',
      'case', 'default', 'break', 'continue', 'type', 'struct', 'interface', 'map',
      'chan', 'go', 'defer', 'select', 'var', 'const', 'true', 'false', 'nil', 'iota',
    ]),
    rust: new Set([
      'fn', 'let', 'mut', 'const', 'pub', 'use', 'mod', 'struct', 'enum', 'impl',
      'trait', 'for', 'in', 'while', 'loop', 'if', 'else', 'match', 'return',
      'async', 'await', 'move', 'ref', 'self', 'Self', 'true', 'false', 'where',
    ]),
    ts: new Set([
      'import', 'from', 'export', 'default', 'const', 'let', 'var', 'function',
      'async', 'await', 'return', 'if', 'else', 'for', 'of', 'in', 'while',
      'switch', 'case', 'break', 'type', 'interface', 'class', 'extends',
      'implements', 'new', 'try', 'catch', 'finally', 'throw', 'true', 'false', 'null', 'undefined',
    ]),
    python: new Set([
      'import', 'from', 'as', 'def', 'async', 'await', 'return', 'if', 'elif',
      'else', 'for', 'in', 'while', 'with', 'class', 'try', 'except', 'finally',
      'raise', 'pass', 'break', 'continue', 'yield', 'lambda', 'True', 'False', 'None',
      'and', 'or', 'not', 'is',
    ]),
    bash: new Set([
      'cd', 'mkdir', 'go', 'curl', 'git', 'export', 'echo', 'ls', 'cat', 'rm',
      'cp', 'mv', 'npm', 'bun', 'cargo', 'python', 'pip', 'pytest', 'docker',
    ]),
  };

  const TYPES = {
    go: new Set([
      'string', 'int', 'int8', 'int16', 'int32', 'int64', 'uint', 'uint8', 'uint16',
      'uint32', 'uint64', 'byte', 'rune', 'bool', 'float32', 'float64', 'error',
      'any', 'Ctx', 'App', 'Group', 'Config', 'Map', 'Store', 'MemoryStore',
      'Broker', 'Message', 'CoAPContext', 'ShadowStore', 'Queue', 'Cron',
      'Server', 'RPCServer', 'RPCClient', 'Middleware', 'Handler',
    ]),
    rust: new Set(['String', 'str', 'usize', 'isize', 'u8', 'u16', 'u32', 'u64', 'i32', 'i64', 'bool', 'Result', 'Option', 'Vec', 'Arc']),
    ts: new Set(['string', 'number', 'boolean', 'void', 'any', 'unknown', 'Promise', 'Record', 'Response', 'Request']),
    python: new Set(['str', 'int', 'float', 'bool', 'list', 'dict', 'bytes', 'Any', 'Optional']),
    bash: new Set([]),
  };

  function detectLang(pre) {
    const explicit = pre.getAttribute('data-lang');
    if (explicit) return explicit.toLowerCase();
    const wrap = pre.closest('.code-wrap');
    const title = wrap?.querySelector('.code-head span')?.textContent?.trim().toLowerCase() || '';
    if (title.endsWith('.go')) return 'go';
    if (title.endsWith('.rs')) return 'rust';
    if (title.endsWith('.ts') || title.endsWith('.tsx') || title.endsWith('.js')) return 'ts';
    if (title.endsWith('.py')) return 'python';
    if (title.includes('terminal') || title.endsWith('.sh') || title === 'bash') return 'bash';
    if (title.includes('layout') || title.includes('tree')) return 'text';
    return 'go';
  }

  function highlightCode(code, lang) {
    if (!code || lang === 'text') return escHtml(code);
    const kwSet = KEYWORDS[lang] || KEYWORDS.go;
    const typeSet = TYPES[lang] || TYPES.go;

    // Single-pass tokenizer: comments, strings, backticks, decorators/tags, numbers, identifiers, operators
    const tokenRe =
      lang === 'python' || lang === 'bash'
        ? /(#[^\n]*)|("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')|(@[A-Za-z_][A-Za-z0-9_.]*)|(\b0x[0-9a-fA-F]+\b|\b\d+(?:\.\d+)?\b)|(\b[A-Za-z_][A-Za-z0-9_]*\b)|([+\-*/%=!<>&|^~?:]+)/g
        : /(\/\/[^\n]*|\/\*[\s\S]*?\*\/)|("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`[^`]*`)|(@[A-Za-z_][A-Za-z0-9_]*)|(\b0x[0-9a-fA-F]+\b|\b\d+(?:\.\d+)?\b)|(\b[A-Za-z_][A-Za-z0-9_]*\b)|([+\-*/%=!<>&|^~?:]+)/g;

    let out = '';
    let last = 0;
    let m;
    while ((m = tokenRe.exec(code)) !== null) {
      if (m.index > last) {
        out += escHtml(code.slice(last, m.index));
      }
      const [full, cmt, str, attr, num, ident, op] = m;
      if (cmt) {
        out += `<span class="tok-cmt">${escHtml(cmt)}</span>`;
      } else if (str) {
        // Go struct tags (`json:"id"`) get attr tint if backtick-wrapped with colon
        const cls = lang === 'go' && str.startsWith('`') && str.includes(':') ? 'tok-attr' : 'tok-str';
        out += `<span class="${cls}">${escHtml(str)}</span>`;
      } else if (attr) {
        out += `<span class="tok-attr">${escHtml(attr)}</span>`;
      } else if (num) {
        out += `<span class="tok-num">${escHtml(num)}</span>`;
      } else if (ident) {
        const nextChar = code[m.index + ident.length];
        if (kwSet.has(ident)) {
          out += `<span class="tok-kw">${escHtml(ident)}</span>`;
        } else if (typeSet.has(ident)) {
          out += `<span class="tok-type">${escHtml(ident)}</span>`;
        } else if (nextChar === '(') {
          out += `<span class="tok-fn">${escHtml(ident)}</span>`;
        } else if (lang === 'bash' && (ident.startsWith('-') || m.index === 0 || code[m.index - 1] === '\n')) {
          out += `<span class="tok-fn">${escHtml(ident)}</span>`;
        } else {
          out += escHtml(ident);
        }
      } else if (op) {
        out += `<span class="tok-op">${escHtml(op)}</span>`;
      } else {
        out += escHtml(full);
      }
      last = tokenRe.lastIndex;
    }
    if (last < code.length) {
      out += escHtml(code.slice(last));
    }
    return out;
  }

  document.addEventListener('DOMContentLoaded', () => {
    // Highlight all <pre> blocks and install-bar code
    document.querySelectorAll('pre').forEach((pre) => {
      const raw = pre.textContent;
      const lang = detectLang(pre);
      pre.innerHTML = highlightCode(raw, lang);
    });

    document.querySelectorAll('.install-bar code').forEach((codeEl) => {
      codeEl.innerHTML = highlightCode(codeEl.textContent, 'bash');
    });

    // Copy buttons (reads el.textContent, which stays clean raw text)
    document.querySelectorAll('[data-copy]').forEach((btn) => {
      btn.addEventListener('click', async () => {
        const targetId = btn.getAttribute('data-copy');
        const el = targetId === 'prev' ? btn.previousElementSibling : document.getElementById(targetId);
        const text = el ? el.textContent.trim() : '';
        try {
          await navigator.clipboard.writeText(text);
          const orig = btn.textContent;
          btn.textContent = 'COPIED';
          btn.classList.add('copied');
          setTimeout(() => { btn.textContent = orig; btn.classList.remove('copied'); }, 1400);
        } catch {}
      });
    });

    // Tab groups
    document.querySelectorAll('[data-tabs]').forEach((group) => {
      const buttons = group.querySelectorAll('.tab-btn');
      const panels = group.querySelectorAll('.tab-panel');
      buttons.forEach((btn, idx) => {
        btn.addEventListener('click', () => {
          buttons.forEach((b) => b.classList.remove('active'));
          panels.forEach((p) => p.classList.remove('active'));
          btn.classList.add('active');
          if (panels[idx]) panels[idx].classList.add('active');
        });
      });
    });

    // Scrollspy for docs sidebar
    const sidebarLinks = Array.from(document.querySelectorAll('.docs-sidebar a[href^="#"]'));
    if (sidebarLinks.length && 'IntersectionObserver' in window) {
      const linkMap = new Map(sidebarLinks.map((a) => [a.getAttribute('href').slice(1), a]));
      const observer = new IntersectionObserver(
        (entries) => {
          entries.forEach((entry) => {
            if (entry.isIntersecting) {
              sidebarLinks.forEach((a) => a.classList.remove('active'));
              const active = linkMap.get(entry.target.id);
              if (active) active.classList.add('active');
            }
          });
        },
        { rootMargin: '-20% 0px -65% 0px', threshold: 0.01 }
      );
      linkMap.forEach((_, id) => {
        const target = document.getElementById(id);
        if (target) observer.observe(target);
      });
    }
  });
})();
