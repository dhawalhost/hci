// The command palette: Ctrl or ⌘ K on any page finds a post, a page of the editor
// or an action. Without this file the menu does the same.
(() => {
  const mac = /Mac|iP/.test(navigator.platform); // there, Ctrl K deletes to the end of the line
  const el = (tag, props = {}, ...children) => {
    const node = Object.assign(document.createElement(tag), props);
    node.append(...children);
    return node;
  };
  const plain = (s) => s.normalize("NFD").replace(/\p{M}/gu, "").toLowerCase();

  const field = el("input", { type: "text", placeholder: "Find a post or a page", autocomplete: "off", spellcheck: false, maxLength: 100 });
  const list = el("div", { id: "jumps", className: "jumps" });
  const note = el("p", { className: "hint" });
  const box = el("dialog", { className: "palette" }, field, list, note);
  for (const [k, v] of Object.entries({ role: "combobox", "aria-label": "Find a post or a page", "aria-controls": "jumps", "aria-expanded": "true", "aria-autocomplete": "list" })) field.setAttribute(k, v);
  list.setAttribute("role", "listbox");
  list.setAttribute("aria-label", "Results");
  note.setAttribute("role", "status");
  box.setAttribute("aria-label", "Jump to");
  document.body.append(box);

  let all = [], chosen = 0;

  // What this page itself can do.
  function here() {
    const press = (name, words, button) => button && { name, words, kind: "This post", run: () => button.click() };
    const publish = document.querySelector("button.hot:is([form=publish], [form=ask])");
    return [
      press("Save", "store", document.querySelector("button[form=write][value=save]")),
      press("Preview", "look", document.querySelector("button[form=write][value=preview]")),
      // Publishing takes one more press, on the button itself.
      publish && { name: `${publish.textContent}…`, words: "send live", kind: "This post", run: () => publish.focus() },
    ].filter(Boolean);
  }

  // Lower is better; -1: not every word is there.
  function rank(item, words) {
    const name = plain(item.name), text = `${name} ${plain(item.words || "")}`;
    if (!words.every((w) => text.includes(w))) return -1;
    if (name === words.join(" ")) return 0;
    if (name.startsWith(words.join(" "))) return 1;
    if (words.every((w) => ` ${name}`.includes(` ${w}`))) return 2;
    return words.every((w) => name.includes(w)) ? 3 : 4;
  }

  function choose(at) {
    const rows = list.children;
    if (!rows.length) return field.removeAttribute("aria-activedescendant");
    chosen = (at + rows.length) % rows.length;
    [...rows].forEach((row, i) => row.setAttribute("aria-selected", String(i === chosen)));
    rows[chosen].scrollIntoView({ block: "nearest" });
    field.setAttribute("aria-activedescendant", rows[chosen].id);
  }

  function show() {
    const words = plain(field.value).split(/\s+/).filter(Boolean);
    const found = words.length
      ? all.map((item) => [rank(item, words), item]).filter(([r]) => r >= 0).sort((a, b) => a[0] - b[0]).map(([, item]) => item)
      : all;
    list.replaceChildren(...found.slice(0, 50).map((item, i) => {
      const row = item.run ? el("button", { type: "button", onclick: () => { box.close(); item.run(); } }) : el("a", { href: item.url });
      if (item.out) Object.assign(row, { target: "_blank", rel: "noreferrer" });
      if (!item.run) row.addEventListener("click", () => box.close());
      Object.assign(row, { id: `jump-${i}`, tabIndex: -1 });
      row.setAttribute("role", "option");
      row.append(el("span", { textContent: item.name }), ...(item.kind ? [el("small", { textContent: item.kind })] : []));
      return row;
    }));
    note.textContent = found.length ? "" : "Nothing matches.";
    choose(0);
  }

  async function open() {
    if (document.querySelector("dialog[open]")) return;
    all = here();
    field.value = "";
    list.replaceChildren();
    note.textContent = "Loading…";
    box.showModal();
    field.focus();
    try {
      const res = await fetch("/go.json");
      if (!res.ok || !res.headers.get("Content-Type")?.includes("json")) throw new Error("signed out");
      const { places, posts } = await res.json();
      // With nothing typed, the posts touched last come first.
      all = [...here(), ...posts.slice(0, 5), ...places, ...posts.slice(5)];
      show();
    } catch {
      note.textContent = "The list did not load. You may be signed out: reload the page.";
    }
  }

  field.addEventListener("input", show);
  field.addEventListener("keydown", (e) => {
    if (e.isComposing) return;
    const by = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    if (by) { e.preventDefault(); choose(chosen + by); }
    if (e.key === "Enter") { e.preventDefault(); list.children[chosen]?.click(); }
  });
  box.addEventListener("click", (e) => { if (e.target === box) box.close(); });
  window.addEventListener("keydown", (e) => {
    if (e.key.toLowerCase() !== "k" || !(mac ? e.metaKey : e.ctrlKey) || e.shiftKey || e.altKey) return;
    e.preventDefault();
    if (box.open) box.close(); else open();
  });
  for (const button of document.querySelectorAll("[data-jump]")) {
    button.hidden = false;
    button.addEventListener("click", () => { button.closest("details")?.removeAttribute("open"); open(); });
  }
})();
