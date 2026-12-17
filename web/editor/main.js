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
    const button = el("button", { type: "button", textContent: label, title, ariaLabel: title });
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
