// The editor's only script. The textarea stays the source of truth and the form
// works without this file; this puts a rich editor on top of it.
import { Editor, Extension } from "@tiptap/core";
import StarterKit from "@tiptap/starter-kit";
import Image from "@tiptap/extension-image";
import { Markdown } from "@tiptap/markdown";

const $ = (s) => document.querySelector(s);
const body = $("#body");
const csrf = $('#write input[name="csrf"]')?.value;

const el = (tag, props = {}, ...children) => {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
};
const status = (text, bad = false) => {
  const s = $("#status");
  if (s) Object.assign(s, { textContent: text, className: bad ? "status bad" : "status" });
};

let dirty = false;
const changed = () => { dirty = true; status("Unsaved changes"); };

async function upload(file) {
  status("Uploading picture…");
  const data = new FormData();
  data.append("file", file);
  try {
    const res = await fetch("/media", { method: "POST", headers: { "X-CSRF-Token": csrf }, body: data });
    const out = await res.json();
    if (!res.ok) throw new Error(out.error);
    status("Picture added");
    return out.url;
  } catch (e) {
    status(e.message && !(e instanceof SyntaxError) ? e.message : "The picture could not be uploaded. Are you still signed in?", true);
    return null;
  }
}

const pictures = (list) => [...(list || [])].filter((f) => f.type.startsWith("image/"));

function chooseFile(then) {
  const input = el("input", { type: "file", accept: "image/jpeg,image/png,image/gif" });
  input.addEventListener("change", () => input.files[0] && then(input.files[0]));
  input.click();
}

// ---- cover --------------------------------------------------------------
function setUpCover() {
  const field = $("#cover"), box = $("#coverbox");
  if (!field || !box) return;
  const show = () => {
    box.replaceChildren();
    if (field.value) box.append(el("img", { src: field.value, alt: "Cover picture" }));
    const pick = el("button", { type: "button", className: "pill quiet", textContent: field.value ? "Change cover" : "Add a cover picture" });
    pick.addEventListener("click", () => chooseFile(set));
    box.append(el("div", { className: "coveractions" }, pick));
    if (field.value) {
      const drop = el("button", { type: "button", className: "pill quiet", textContent: "Remove cover" });
      drop.addEventListener("click", () => { field.value = ""; changed(); show(); });
      box.lastChild.append(drop);
    }
  };
  const set = async (file) => {
    const url = await upload(file);
    if (url) { field.value = url; changed(); show(); }
  };
  box.addEventListener("dragover", (e) => e.preventDefault());
  box.addEventListener("drop", (e) => {
    e.preventDefault();
    const [f] = pictures(e.dataTransfer.files);
    if (f) set(f);
  });
  show();
}

// ---- rich text ----------------------------------------------------------
// Line icons for the toolbar, drawn as SVG paths so the page needs no images.
const icons = {
  Link: "M10 14a4 4 0 0 0 6 0l3-3a4 4 0 0 0-6-6l-1 1M14 10a4 4 0 0 0-6 0l-3 3a4 4 0 0 0 6 6l1-1",
  "Inline code": "M8 7l-5 5 5 5M16 7l5 5-5 5",
  "Bulleted list": "M9 6h11M9 12h11M9 18h11M4 6h.01M4 12h.01M4 18h.01",
  "Numbered list": "M10 6h10M10 12h10M10 18h10M4 4l1.5-.5V9M3.5 15.5a1.5 1.5 0 0 1 3 .5c0 1-3 2.5-3 3.5h3",
  Quote: "M5 17c3-1 4-3 4-6V7H4v5h4M15 17c3-1 4-3 4-6V7h-5v5h4",
  "Code block": "M4 4h16v16H4zM10 9l-3 3 3 3M14 9l3 3-3 3",
  Divider: "M4 12h16",
  "Add a picture": "M4 5h16v14H4zM4 16l5-5 4 4 3-3 4 4M15 9h.01",
  Undo: "M9 7L4 12l5 5M4 12h10a6 6 0 0 1 6 6",
  Redo: "M15 7l5 5-5 5M20 12H10a6 6 0 0 0-6 6",
};
function icon(d) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  const path = document.createElementNS("http://www.w3.org/2000/svg", "path");
  for (const [k, v] of Object.entries({ viewBox: "0 0 24 24", fill: "none", stroke: "currentColor", "stroke-width": "2", "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true" })) svg.setAttribute(k, v);
  path.setAttribute("d", d);
  svg.append(path);
  return svg;
}

// The blog has no nested lists, so Tab must not make them.
const FlatLists = Extension.create({
  name: "flatLists",
  priority: 1000,
  addKeyboardShortcuts() {
    return { Tab: () => this.editor.isActive("listItem") };
  },
});

function setUpRichText() {
  if (!body || "plain" in body.dataset) return;
  const mount = el("div", { className: "rich" });
  const toolbar = el("div", { className: "toolbar", role: "toolbar", ariaLabel: "Formatting" });
  body.before(toolbar, mount);
  // A toolbar click must not take the cursor out of the text, or fast typing is lost.
  toolbar.addEventListener("mousedown", (e) => e.preventDefault());

  const insertPictures = async (editor, files) => {
    for (const file of files) {
      const src = await upload(file);
      if (src) editor.chain().focus().setImage({ src, alt: file.name.replace(/\.[^.]+$/, "") }).run();
    }
  };

  const editor = new Editor({
    element: mount,
    injectCSS: false, // the page's security policy allows no inline styles
    extensions: [
      StarterKit.configure({ underline: false, heading: { levels: [1, 2, 3, 4, 5, 6] }, link: { openOnClick: false, autolink: true } }),
      Image,
      Markdown,
      FlatLists,
    ],
    content: body.value,
    contentType: "markdown",
    editorProps: {
      attributes: { class: "prose", role: "textbox", "aria-label": "Text", "aria-multiline": "true" },
      handlePaste: (_, event) => {
        const files = pictures(event.clipboardData?.files);
        if (files.length) insertPictures(editor, files);
        return files.length > 0;
      },
      handleDrop: (_, event) => {
        const files = pictures(event.dataTransfer?.files);
        if (files.length) { event.preventDefault(); insertPictures(editor, files); }
        return files.length > 0;
      },
    },
    onUpdate: () => { body.value = editor.getMarkdown(); changed(); },
    onTransaction: () => { mount.classList.toggle("empty", editor?.isEmpty ?? !body.value.trim()); refresh(); },
  });

  const run = (f) => f(editor.chain().focus()).run();
  const link = () => {
    const url = window.prompt("Link address (empty removes the link)", editor.getAttributes("link").href || "https://");
    if (url === null) return;
    run((c) => (url.trim() && url !== "https://" ? c.extendMarkRange("link").setLink({ href: url.trim() }) : c.extendMarkRange("link").unsetLink()));
  };
  const describe = () => {
    const alt = window.prompt("Describe the picture for people who cannot see it", editor.getAttributes("image").alt || "");
    if (alt !== null) run((c) => c.updateAttributes("image", { alt }));
  };
  const buttons = [
    ["Text", "Normal text", (c) => c.setParagraph(), () => editor.isActive("paragraph")],
    ["H2", "Heading", (c) => c.toggleHeading({ level: 2 }), () => editor.isActive("heading", { level: 2 })],
    ["H3", "Small heading", (c) => c.toggleHeading({ level: 3 }), () => editor.isActive("heading", { level: 3 })],
    null,
    ["B", "Bold", (c) => c.toggleBold(), () => editor.isActive("bold")],
    ["I", "Italic", (c) => c.toggleItalic(), () => editor.isActive("italic")],
    ["S", "Strikethrough", (c) => c.toggleStrike(), () => editor.isActive("strike")],
    ["Code", "Inline code", (c) => c.toggleCode(), () => editor.isActive("code")],
    ["Link", "Link", link, () => editor.isActive("link")],
    null,
    ["• —", "Bulleted list", (c) => c.toggleBulletList(), () => editor.isActive("bulletList")],
    ["1.", "Numbered list", (c) => c.toggleOrderedList(), () => editor.isActive("orderedList")],
    ["Quote", "Quote", (c) => c.toggleBlockquote(), () => editor.isActive("blockquote")],
    ["{ }", "Code block", (c) => c.toggleCodeBlock(), () => editor.isActive("codeBlock")],
    ["—", "Divider", (c) => c.setHorizontalRule()],
    ["Picture", "Add a picture", () => chooseFile((f) => insertPictures(editor, [f]))],
    ["Alt text", "Describe the selected picture", describe, null, () => editor.isActive("image")],
    null,
    ["↶", "Undo", (c) => c.undo()],
    ["↷", "Redo", (c) => c.redo()],
  ];
  const updates = [];
  for (const b of buttons) {
    if (!b) { toolbar.append(el("span", { className: "gap" })); continue; }
    const [label, title, action, active, visible] = b;
    const button = el("button", { type: "button", title, ariaLabel: title }, icons[title] ? icon(icons[title]) : label);
    button.addEventListener("click", () => (action === link || action === describe || label === "Picture" ? action() : run(action)));
    toolbar.append(button);
    if (active) updates.push(() => button.setAttribute("aria-pressed", String(active())));
    if (visible) updates.push(() => { button.hidden = !visible(); });
  }
  function refresh() { for (const u of updates) u(); }

  // Switch between the rich editor and the Markdown behind it.
  const mode = el("button", { type: "button", className: "mode", textContent: "Markdown" });
  toolbar.append(mode);
  let rich = true;
  mode.addEventListener("click", () => {
    rich = !rich;
    if (rich) editor.commands.setContent(body.value, { contentType: "markdown", emitUpdate: false });
    mount.hidden = !rich;
    body.hidden = rich;
    mode.textContent = rich ? "Markdown" : "Rich text";
    for (const b of toolbar.querySelectorAll("button:not(.mode)")) b.disabled = !rich;
  });
  body.hidden = true;
  mount.classList.toggle("empty", editor.isEmpty);
  refresh();
}

// The title and summary wrap like text but stay one line of it.
function setUpHeading() {
  for (const field of document.querySelectorAll("textarea.title, textarea.standfirst")) {
    field.addEventListener("keydown", (e) => { if (e.key === "Enter") e.preventDefault(); });
    if (CSS.supports("field-sizing", "content")) continue;
    const grow = () => { field.style.height = "auto"; field.style.height = `${field.scrollHeight}px`; };
    field.addEventListener("input", grow);
    grow();
  }
}

setUpHeading();
setUpCover();
setUpRichText();

// Do not lose writing by accident.
const form = $("#write");
if (form) {
  form.addEventListener("input", changed);
  let leaving = false;
  form.addEventListener("submit", () => { leaving = true; });
  window.addEventListener("beforeunload", (e) => { if (dirty && !leaving) e.preventDefault(); });
  window.addEventListener("keydown", (e) => {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "s") {
      e.preventDefault();
      form.requestSubmit($('button[value="save"]'));
    }
  });
}
