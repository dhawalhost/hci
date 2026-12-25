// The editor's only script. The textarea stays the source of truth and the form
// works without this file; this puts a rich editor on top of it.
import { Editor, Extension } from "@tiptap/core";
import StarterKit from "@tiptap/starter-kit";
import Image from "@tiptap/extension-image";
import { Markdown } from "@tiptap/markdown";
import { Plugin } from "@tiptap/pm/state";
import { Decoration, DecorationSet } from "@tiptap/pm/view";
import * as table from "./tables.js";
import { pastedTasks, tasks } from "./tasks.js";
import { addFootnote, canAddFootnote, footnotes } from "./footnotes.js";

const $ = (s) => document.querySelector(s);
const body = $("#body");
const csrf = $('#write input[name="csrf"], #files input[name="csrf"]')?.value;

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

// A phone's photo is often larger than the server takes, and than anybody needs.
const maxPicture = 5 << 20;
async function lighter(file) {
  if (file.size <= maxPicture || file.type === "image/gif") return file;
  const bitmap = await createImageBitmap(file);
  const by = Math.min(1, 3000 / Math.max(bitmap.width, bitmap.height));
  const canvas = el("canvas", { width: Math.round(bitmap.width * by), height: Math.round(bitmap.height * by) });
  const pen = canvas.getContext("2d");
  pen.fillStyle = "#fff"; // a JPEG has no see-through parts
  pen.fillRect(0, 0, canvas.width, canvas.height);
  pen.drawImage(bitmap, 0, 0, canvas.width, canvas.height);
  bitmap.close();
  const blob = await new Promise((done) => canvas.toBlob(done, "image/jpeg", 0.88));
  return blob ? new File([blob], file.name.replace(/\.[^.]+$/, "") + ".jpg", { type: "image/jpeg" }) : file;
}

async function upload(file) {
  status("Uploading picture…");
  file = await lighter(file).catch(() => file);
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

// Sound, video and downloads. The file itself is the request, so that a large
// one is never in memory, and the reader of this page sees how far it is.
function uploadFile(file, tell = status) {
  return new Promise((done) => {
    const req = new XMLHttpRequest();
    const failed = (text) => { tell(text || "The file could not be uploaded. Are you still signed in?", true); done(null); };
    req.open("POST", `/files?name=${encodeURIComponent(file.name)}`);
    req.setRequestHeader("X-CSRF-Token", csrf);
    req.setRequestHeader("Content-Type", "application/octet-stream");
    req.responseType = "json";
    req.upload.addEventListener("progress", (e) => tell(e.loaded < e.total ? `Uploading ${file.name}, ${Math.floor(e.loaded / e.total * 100)}%` : `Saving ${file.name}…`));
    req.addEventListener("error", () => failed());
    req.addEventListener("load", () => {
      if (req.status !== 200) return failed(req.response?.error);
      tell(`${file.name} added`);
      done(req.response);
    });
    tell(`Uploading ${file.name}…`);
    req.send(file);
  });
}
const fileBlock = (f, name) => `[${label(name.replace(/\.[^.]+$/, ""))}](${f.url} "${f.kind === "file" ? `file: ${f.about}` : f.kind}")`;

const pictures = (list) => [...(list || [])].filter((f) => f.type.startsWith("image/"));

function chooseFile(then, multiple = false, accept = "image/jpeg,image/png,image/gif,image/webp") {
  const input = el("input", { type: "file", accept, multiple });
  input.addEventListener("change", () => input.files[0] && then(multiple ? [...input.files] : input.files[0]));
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
      if (canCrop(field.value)) {
        const cut = el("button", { type: "button", className: "pill quiet", textContent: "Crop" });
        cut.addEventListener("click", () => cropPicture(field.value, (url) => { field.value = url; changed(); show(); }));
        box.lastChild.append(cut);
      }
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

// ---- crop ----------------------------------------------------------------
// Only our own pictures: a browser does not let a page read another site's.
const canCrop = (src) => /^\/media\/[0-9a-f]{64}\.(jpg|png|webp)/.test(src || "");

function cropPicture(src, then) {
  const view = el("canvas", { tabIndex: 0, className: "cropview" });
  view.setAttribute("aria-label", "The part to keep. Arrow keys move it; with Shift they change its size.");
  view.setAttribute("role", "img");
  const shape = el("select", {}, ...[["", "Any shape"], ["1.7778", "Wide, 16:9"], ["1.3333", "4:3"], ["1", "Square"], ["0.8", "Tall, 4:5"]].map(([value, text]) => el("option", { value, textContent: text })));
  const gray = el("input", { type: "checkbox" });
  const button = (text, className, act) => { const b = el("button", { type: "button", className, textContent: text }); b.addEventListener("click", act); return b; };
  const save = button("Use this", "pill hot", () => finish());
  const box = el("dialog", { className: "crop" },
    el("h2", { textContent: "Crop the picture" }), view,
    el("div", { className: "actions" }, el("label", {}, "Shape ", shape), button("Turn", "pill", () => turn()), el("label", { className: "check" }, gray, " Black and white")),
    el("p", { className: "hint", textContent: "Drag inside the frame to move it, or an edge to change it. The original stays as it is." }),
    el("div", { className: "actions" }, save, button("Cancel", "pill", () => box.close())));
  box.addEventListener("close", () => box.remove());
  document.body.append(box);
  box.showModal();

  const pen = view.getContext("2d");
  let whole = null, keep = null, scale = 1; // the picture, the part to keep in its pixels, and pixels shown for each
  const ratio = () => Number(shape.value) || 0;
  const clamp = (n, low, high) => Math.min(Math.max(n, low), high);

  const draw = () => {
    if (!whole) return;
    pen.filter = gray.checked ? "grayscale(1)" : "none";
    pen.drawImage(whole, 0, 0, view.width, view.height);
    pen.filter = "none";
    const [x, y, w, h] = [keep.x, keep.y, keep.w, keep.h].map((n) => n * scale);
    pen.fillStyle = "rgba(20, 10, 5, .6)";
    pen.fillRect(0, 0, view.width, y);
    pen.fillRect(0, y + h, view.width, view.height - y - h);
    pen.fillRect(0, y, x, h);
    pen.fillRect(x + w, y, view.width - x - w, h);
    pen.strokeStyle = "#fff";
    pen.lineWidth = 2;
    pen.strokeRect(x + 1, y + 1, w - 2, h - 2);
    pen.fillStyle = "#ff5925";
    for (const [cx, cy] of [[x, y], [x + w, y], [x, y + h], [x + w, y + h]]) {
      pen.beginPath();
      pen.arc(clamp(cx, 7, view.width - 7), clamp(cy, 7, view.height - 7), 6, 0, 7);
      pen.fill();
    }
  };
  // The largest frame of the chosen shape, in the middle.
  const reset = () => {
    const r = ratio() || whole.width / whole.height;
    const w = Math.min(whole.width, whole.height * r), h = w / r;
    keep = { x: (whole.width - w) / 2, y: (whole.height - h) / 2, w, h };
    draw();
  };
  const show = (canvas) => {
    whole = canvas;
    scale = Math.min(1, Math.min(640, window.innerWidth - 72) / whole.width, Math.max(200, window.innerHeight - 320) / whole.height);
    view.width = Math.round(whole.width * scale);
    view.height = Math.round(whole.height * scale);
    reset();
  };
  const turn = () => {
    if (!whole) return;
    const canvas = el("canvas", { width: whole.height, height: whole.width }), p = canvas.getContext("2d");
    p.translate(canvas.width, 0);
    p.rotate(Math.PI / 2);
    p.drawImage(whole, 0, 0);
    show(canvas);
  };
  const smallest = () => Math.min(32, whole.width, whole.height);
  // stretch puts the corner opposite (ax, ay) at (x, y).
  const stretch = (ax, ay, x, y) => {
    x = clamp(x, 0, whole.width);
    y = clamp(y, 0, whole.height);
    let w = Math.abs(x - ax), h = Math.abs(y - ay);
    const r = ratio();
    if (r) { w = Math.min(Math.max(w, h * r), x < ax ? ax : whole.width - ax, (y < ay ? ay : whole.height - ay) * r); h = w / r; }
    if (w < smallest() || h < smallest()) return;
    keep = { x: x < ax ? ax - w : ax, y: y < ay ? ay - h : ay, w, h };
    draw();
  };
  const move = (x, y) => {
    keep.x = clamp(x, 0, whole.width - keep.w);
    keep.y = clamp(y, 0, whole.height - keep.h);
    draw();
  };

  let drag = null;
  const at = (e) => { const f = view.getBoundingClientRect(); return [(e.clientX - f.left) / f.width * whole.width, (e.clientY - f.top) / f.height * whole.height]; };
  view.addEventListener("pointerdown", (e) => {
    if (!whole) return;
    const [x, y] = at(e), near = 18 / scale, { x: kx, y: ky, w, h } = keep;
    const left = Math.abs(x - kx) < near, right = Math.abs(x - kx - w) < near, top = Math.abs(y - ky) < near, bottom = Math.abs(y - ky - h) < near;
    const inside = x > kx - near && x < kx + w + near && y > ky - near && y < ky + h + near;
    if (inside && (left || right || top || bottom)) {
      // An edge moves alone; the corner it does not touch stays.
      drag = (nx, ny) => stretch(left ? kx + w : kx, top ? ky + h : ky, left || right ? nx : kx + w, top || bottom ? ny : ky + h);
    } else if (inside) {
      drag = (nx, ny) => move(kx + nx - x, ky + ny - y);
    } else {
      drag = (nx, ny) => stretch(clamp(x, 0, whole.width), clamp(y, 0, whole.height), nx, ny);
    }
    view.setPointerCapture(e.pointerId);
    e.preventDefault();
    view.focus();
  });
  view.addEventListener("pointermove", (e) => drag?.(...at(e)));
  for (const over of ["pointerup", "pointercancel"]) view.addEventListener(over, () => { drag = null; });
  view.addEventListener("keydown", (e) => {
    const way = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[e.key];
    if (!way || !whole) return;
    e.preventDefault();
    const step = Math.max(whole.width, whole.height) / 50, [dx, dy] = way.map((n) => n * step);
    if (!e.shiftKey) move(keep.x + dx, keep.y + dy);
    else if (ratio()) { const w = keep.w + dx + dy; stretch(keep.x, keep.y, keep.x + w, keep.y + w / ratio()); }
    else stretch(keep.x, keep.y, keep.x + keep.w + dx, keep.y + keep.h + dy);
  });
  shape.addEventListener("change", () => whole && reset());
  gray.addEventListener("change", draw);

  const finish = async () => {
    if (!whole) return;
    save.disabled = true;
    const out = el("canvas", { width: Math.round(keep.w), height: Math.round(keep.h) }), p = out.getContext("2d");
    if (gray.checked) p.filter = "grayscale(1)";
    p.drawImage(whole, keep.x, keep.y, keep.w, keep.h, 0, 0, out.width, out.height);
    const type = /\.png/.test(src) ? "image/png" : "image/jpeg";
    const blob = await new Promise((done) => out.toBlob(done, type, 0.9));
    const url = blob && await upload(new File([blob], "crop", { type }));
    save.disabled = false;
    if (url) { box.close(); then(url); }
  };

  const picture = new window.Image();
  picture.addEventListener("load", () => {
    const by = Math.min(1, 4000 / Math.max(picture.naturalWidth, picture.naturalHeight));
    const canvas = el("canvas", { width: Math.round(picture.naturalWidth * by), height: Math.round(picture.naturalHeight * by) });
    canvas.getContext("2d").drawImage(picture, 0, 0, canvas.width, canvas.height);
    show(canvas);
  });
  picture.addEventListener("error", () => { box.close(); status("The picture could not be opened", true); });
  picture.src = src.replace(/[?#].*$/, "");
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
  "Add a block": "M12 5v14M5 12h14",
  "Row above": "M4 13h16v7H4zM12 3v6M9 6h6",
  "Row below": "M4 4h16v7H4zM12 15v6M9 18h6",
  "Column before": "M13 4h7v16h-7zM3 12h6M6 9v6",
  "Column after": "M4 4h7v16H4zM15 12h6M18 9v6",
  "Align the column": "M4 6h16M7 12h10M4 18h16",
  "Delete the row": "M4 8h16v8H4zM10 10l4 4M14 10l-4 4",
  "Delete the column": "M8 4h8v16H8zM10 10l4 4M14 10l-4 4",
  "Delete the table": "M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13",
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
    return { Tab: () => this.editor.isActive("listItem") || this.editor.isActive("taskItem") };
  },
});

// ---- blocks ---------------------------------------------------------------
// A block is ordinary Markdown with a marker, so other places can still show it:
// "> [!TIP] Title" is a callout, [Go](address "button") a button. This draws them
// as blocks while they are written.
const markerText = /^\[!([A-Za-z]+)\]/;
const callouts = ["note", "tip", "important", "warning", "caution", "toggle", "product", "header", "email", "members", "visitors", "label", "previewend"];
const cards = { button: "Button", bookmark: "Link preview", embed: "Player", signup: "Sign-up form", audio: "Sound", video: "Video", file: "File" };

const Blocks = Extension.create({
  name: "blocks",
  addProseMirrorPlugins() {
    return [new Plugin({
      props: {
        decorations({ doc }) {
          const found = [];
          doc.descendants((node, pos) => {
            if (node.type.name === "blockquote") {
              const m = node.firstChild?.isTextblock && node.firstChild.textContent.match(markerText);
              if (m && callouts.includes(m[1].toLowerCase())) {
                found.push(Decoration.node(pos, pos + node.nodeSize, { "data-block": m[1].toLowerCase() }));
                found.push(Decoration.inline(pos + 2, pos + 2 + m[0].length, { class: "marker" }));
              }
            } else if (node.type.name === "paragraph" && node.childCount === 1) {
              const title = node.firstChild.marks?.find((x) => x.type.name === "link")?.attrs.title || "";
              const kind = cards[title.split(":")[0]];
              if (kind) found.push(Decoration.node(pos, pos + node.nodeSize, { "data-card": kind }));
            } else if (node.type.name === "image" && node.attrs.title) {
              const caption = node.attrs.title;
              found.push(Decoration.widget(pos + node.nodeSize, () => el("span", { className: "caption", textContent: caption }), { key: caption, side: -1 }));
            }
          });
          return DecorationSet.create(doc, found);
        },
      },
    })];
  },
});

// The serializer escapes the marker's brackets, which would make it plain text.
const unescapeMarkers = (text) => text.replace(/^(>[ \t]*)\\\[!([A-Za-z]+)\\\]/gm, "$1[!$2]");

const post = (path, fields) => fetch(path, { method: "POST", body: new URLSearchParams({ csrf, ...fields }) });

const label = (text) => text.replace(/[\\[\]`*_<]/g, "\\$&").replace(/\s+/g, " ").trim();
const inTitle = (text) => text.replace(/[\\"]/g, "\\$&").replace(/\s+/g, " ").trim();
function askAddress(question) {
  const typed = window.prompt(question, "https://")?.trim();
  if (!typed || typed === "https://") return null;
  if (!/^https?:\/\/[^\s"<>]+$/.test(typed)) { status("That is not a web address", true); return null; }
  return typed.replaceAll("(", "%28").replaceAll(")", "%29");
}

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

  const insertFiles = async (editor, files) => {
    for (const file of files) {
      const f = await uploadFile(file);
      if (f) editor.chain().focus().insertContent(fileBlock(f, file.name), { contentType: "markdown" }).run();
    }
  };
  // Files dropped or pasted: pictures become pictures, the rest players and downloads.
  const take = (editor, list) => {
    const all = [...(list || [])], shown = pictures(all);
    if (shown.length) insertPictures(editor, shown);
    const rest = all.filter((f) => !shown.includes(f));
    if (rest.length) insertFiles(editor, rest);
    return all.length > 0;
  };

  const editor = new Editor({
    element: mount,
    injectCSS: false, // the page's security policy allows no inline styles
    extensions: [
      StarterKit.configure({ underline: false, heading: { levels: [1, 2, 3, 4, 5, 6] }, link: { openOnClick: false, autolink: true } }),
      // Pictures sit in a line of text, so several of them together can be a gallery.
      Image.configure({ inline: true }),
      Markdown,
      FlatLists,
      Blocks,
      ...table.tables,
      ...footnotes,
      ...tasks,
    ],
    content: body.value,
    contentType: "markdown",
    editorProps: {
      attributes: { class: "prose", role: "textbox", "aria-label": "Text", "aria-multiline": "true" },
      transformPastedHTML: pastedTasks,
      handleKeyDown: (_, event) => menu.key(event),
      handlePaste: (_, event) => {
        const files = pictures(event.clipboardData?.files);
        return files.length > 0 && take(editor, event.clipboardData.files);
      },
      handleDrop: (_, event) => {
        const dropped = take(editor, event.dataTransfer?.files);
        if (dropped) event.preventDefault();
        return dropped;
      },
    },
    onUpdate: () => { body.value = unescapeMarkers(editor.getMarkdown()); changed(); },
    onBlur: () => menu.hide(),
    onTransaction: () => { mount.classList.toggle("empty", editor?.isEmpty ?? !body.value.trim()); refresh(); menu?.look(); },
  });

  const menu = slashMenu(editor, mount, insertPictures, insertFiles);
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
  const caption = () => {
    const title = window.prompt("Caption, shown under the picture (empty removes it)", editor.getAttributes("image").title || "");
    if (title !== null) run((c) => c.updateAttributes("image", { title: title.trim() || null }));
  };
  const isWide = () => (editor.getAttributes("image").src || "").endsWith("#wide");
  const wide = () => {
    const { src } = editor.getAttributes("image");
    run((c) => c.updateAttributes("image", { src: isWide() ? src.slice(0, -5) : src + "#wide" }));
  };
  const crop = () => {
    const { src } = editor.getAttributes("image"), from = editor.state.selection.from;
    cropPicture(src, (url) => editor.chain().setNodeSelection(from).updateAttributes("image", { src: url + (src.endsWith("#wide") ? "#wide" : "") }).focus().run());
  };
  const keep = async () => {
    const name = window.prompt("Name this snippet");
    if (!name?.trim()) return;
    const { from, to } = editor.state.selection;
    let content = editor.state.doc.slice(from, to).content.toJSON();
    if (!editor.state.schema.nodes[content[0].type].isBlock) content = [{ type: "paragraph", content }];
    const res = await post("/snippets", { name, body: unescapeMarkers(editor.markdown.serialize({ type: "doc", content })) }).catch(() => null);
    menu.forget();
    status(res?.ok ? "Snippet saved" : "The snippet could not be saved", !res?.ok);
  };
  const footnote = () => { addFootnote(editor); };
  const direct = new Set([link, describe, caption, wide, crop, keep, footnote]);
  const inTable = () => table.isInTable(editor.state);
  const tableButton = (title, command) => {
    const act = () => { command(editor.state, editor.view.dispatch); editor.commands.focus(); };
    direct.add(act);
    return [title, title, act, null, inTable];
  };
  // A cell and a footnote hold a line of text, and nothing else.
  const lineOnly = () => inTable() || editor.isActive("footnote");
  const onPicture = () => editor.isActive("image");
  const buttons = [
    ["+", "Add a block", () => menu.open()],
    null,
    ["Text", "Normal text", (c) => c.setParagraph(), () => editor.isActive("paragraph")],
    ["H2", "Heading", (c) => c.toggleHeading({ level: 2 }), () => editor.isActive("heading", { level: 2 })],
    ["H3", "Small heading", (c) => c.toggleHeading({ level: 3 }), () => editor.isActive("heading", { level: 3 })],
    null,
    ["B", "Bold", (c) => c.toggleBold(), () => editor.isActive("bold")],
    ["I", "Italic", (c) => c.toggleItalic(), () => editor.isActive("italic")],
    ["S", "Strikethrough", (c) => c.toggleStrike(), () => editor.isActive("strike")],
    ["Code", "Inline code", (c) => c.toggleCode(), () => editor.isActive("code")],
    ["Link", "Link", link, () => editor.isActive("link")],
    ["a¹", "Footnote", footnote],
    null,
    ["• —", "Bulleted list", (c) => c.toggleBulletList(), () => editor.isActive("bulletList")],
    ["1.", "Numbered list", (c) => c.toggleOrderedList(), () => editor.isActive("orderedList")],
    ["Quote", "Quote", (c) => c.toggleBlockquote(), () => editor.isActive("blockquote")],
    ["{ }", "Code block", (c) => c.toggleCodeBlock(), () => editor.isActive("codeBlock")],
    ["—", "Divider", (c) => c.setHorizontalRule()],
    ["Picture", "Add a picture", () => chooseFile((f) => insertPictures(editor, [f]))],
    ["Alt text", "Describe the selected picture", describe, null, onPicture],
    ["Caption", "Caption of the selected picture", caption, null, onPicture],
    ["Wide", "Wider than the text", wide, isWide, onPicture],
    ["Crop", "Crop or turn the picture", crop, null, () => onPicture() && canCrop(editor.getAttributes("image").src)],
    ["Keep", "Save the selected text as a snippet", keep, null, () => !editor.state.selection.empty && !onPicture() && !inTable()],
    null,
    tableButton("Row above", table.addRowBefore),
    tableButton("Row below", table.addRowAfter),
    tableButton("Column before", table.addColumnBefore),
    tableButton("Column after", table.addColumnAfter),
    tableButton("Align the column", table.alignColumn),
    tableButton("Delete the row", table.deleteRow),
    tableButton("Delete the column", table.deleteColumn),
    tableButton("Delete the table", table.deleteTable),
    ["↶", "Undo", (c) => c.undo()],
    ["↷", "Redo", (c) => c.redo()],
  ];
  const blockButtons = new Set(["Normal text", "Heading", "Small heading", "Bulleted list", "Numbered list", "Quote", "Code block", "Divider"]);
  const updates = [];
  let rich = true;
  for (const b of buttons) {
    if (!b) { toolbar.append(el("span", { className: "gap" })); continue; }
    const [label, title, action, active, visible] = b;
    const button = el("button", { type: "button", title, ariaLabel: title }, icons[title] ? icon(icons[title]) : label);
    button.addEventListener("click", () => (direct.has(action) || label === "Picture" || label === "+" ? action() : run(action)));
    toolbar.append(button);
    if (active) updates.push(() => button.setAttribute("aria-pressed", String(active())));
    if (visible === inTable) button.className = "tabletool";
    if (visible) updates.push(() => { button.hidden = !visible(); });
    if (blockButtons.has(title)) updates.push(() => { button.disabled = !rich || lineOnly(); });
    if (action === footnote) updates.push(() => { button.disabled = !rich || !canAddFootnote(editor); });
  }
  function refresh() { for (const u of updates) u(); }

  // Switch between the rich editor and the Markdown behind it.
  const mode = el("button", { type: "button", className: "mode", textContent: "Markdown" });
  toolbar.append(mode);
  mode.addEventListener("click", () => {
    rich = !rich;
    if (rich) editor.commands.setContent(body.value, { contentType: "markdown", emitUpdate: false });
    mount.hidden = !rich;
    body.hidden = rich;
    mode.textContent = rich ? "Markdown" : "Rich text";
    for (const b of toolbar.querySelectorAll("button:not(.mode)")) b.disabled = !rich;
    refresh();
  });
  body.hidden = true;
  mount.classList.toggle("empty", editor.isEmpty);
  refresh();
}

// ---- the "/" menu ---------------------------------------------------------
function slashMenu(editor, mount, insertPictures, insertFiles) {
  const box = el("div", { className: "slash", id: "slash", hidden: true, role: "listbox", ariaLabel: "Add a block" });
  mount.append(box);
  let shown = [], at = 0, snippets = null, dismissed = false;

  const put = (text) => editor.chain().focus().insertContent(text, { contentType: "markdown" }).run();
  const aside = (kind, text) => () => put(`> [!${kind}] Title\n>\n> ${text}`);
  const items = [
    ["Heading", "Start a section", () => editor.chain().focus().setHeading({ level: 2 }).run()],
    ["Small heading", "Inside a section", () => editor.chain().focus().setHeading({ level: 3 }).run()],
    ["Picture", "Upload one", () => chooseFile((f) => insertPictures(editor, [f]))],
    ["Gallery", "Several pictures side by side", () => chooseFile(async (files) => {
      const urls = [];
      for (const f of files.slice(0, 9)) { const u = await upload(f); if (u) urls.push(u); }
      if (urls.length) editor.chain().focus().insertContent({ type: "paragraph", content: urls.flatMap((src, i) => (i ? [{ type: "text", text: " " }] : []).concat({ type: "image", attrs: { src, alt: "" } })) }).run();
    }, true)],
    ["Sound", "A recording or song with a player", () => chooseFile((f) => insertFiles(editor, [f]), false, "audio/*,.mp3,.m4a,.ogg,.wav,.flac")],
    ["Video", "Your own video with a player", () => chooseFile((f) => insertFiles(editor, [f]), false, "video/mp4,video/webm,.mov,.m4v")],
    ["File", "Something to download", () => chooseFile((f) => insertFiles(editor, [f]), false, "")],
    ["Bulleted list", "", () => editor.chain().focus().toggleBulletList().run()],
    ["Numbered list", "", () => editor.chain().focus().toggleOrderedList().run()],
    ["Task list", "Things to tick off", () => editor.chain().focus().toggleTaskList().run()],
    ["Quote", "", () => editor.chain().focus().toggleBlockquote().run()],
    ["Code block", "", () => editor.chain().focus().toggleCodeBlock().run()],
    ["Table", "Rows and columns", () => table.insertTable(editor)],
    ["Divider", "", () => editor.chain().focus().setHorizontalRule().run()],
    ["Note", "A callout for something extra", aside("NOTE", "What to know.")],
    ["Tip", "A callout for good advice", aside("TIP", "What helps.")],
    ["Warning", "A callout for a risk", aside("WARNING", "What can go wrong.")],
    ["Toggle", "Opens and closes", aside("TOGGLE", "Hidden until it is opened.")],
    ["Product", "A thing you write about, with stars, a picture and a button", () => {
      const url = askAddress("Where can readers get it? Cancel to leave out the button.");
      put(`> [!PRODUCT] Name ★★★★☆\n>\n> What it is like.${url ? `\n>\n> [Get it](${url} "button")` : ""}`);
    }],
    ["Header", "A large opening for a page. Add a picture inside to put it behind the words", () => put("> [!HEADER] Title\n>\n> One line about it.")],
    ["Only in emails", "The blog leaves it out; {name} is the reader's name", () => put('> [!EMAIL]\n>\n> Hi {name, "there"},')],
    ["Only for members", "Readers who are signed in", () => put("> [!MEMBERS]\n>\n> What only members see.")],
    ["Only for some members", "Those with a label you name", () => {
      const name = window.prompt("Which label? Use commas for more than one.");
      if (name?.trim()) put(`> [!LABEL] ${label(name)}\n>\n> What only they see.`);
    }],
    ["Only for visitors", "Readers who are not signed in", () => put("> [!VISITORS]\n>\n> What members do not see.")],
    ["End of the public part", "In a post for members, everybody reads up to here", () => put("> [!PREVIEWEND]")],
    ["Sign-up form", "Readers leave their email address", () => put('[Subscribe](/subscribe "signup")')],
    ["Button", "A link that stands out", () => {
      const url = askAddress("Where does the button go?");
      const text = url && window.prompt("Words on the button");
      if (text?.trim()) put(`[${label(text)}](${url} "button")`);
    }],
    ["Link preview", "A card with the page's title", async () => {
      const url = askAddress("Address of the page");
      if (!url) return;
      status("Reading the page…");
      const seen = await post("/unfurl", { url }).then((r) => r.json()).catch(() => ({}));
      status(seen.title ? "Link added" : "The page gave no title, so the link shows its address");
      put(`[${label(seen.title || url)}](${url} "bookmark${seen.about ? `: ${inTitle(seen.about)}` : ""}")`);
    }],
    ["Player", "YouTube, Vimeo, Spotify, SoundCloud or CodePen", () => {
      const url = askAddress("Address of the video, song or pen");
      if (url) put(`[${label(url)}](${url} "embed")`);
    }],
  ];

  // The text typed after "/", if the line holds nothing else.
  const query = () => {
    const { $from, empty } = editor.state.selection;
    const m = empty && $from.parent.type.name === "paragraph" && $from.parentOffset === $from.parent.content.size && $from.parent.textContent.match(/^\/([\p{L} ]{0,20})$/u);
    return m ? m[1].toLowerCase() : null;
  };
  const hide = () => { box.hidden = true; };
  const choose = (item) => {
    hide();
    const { $from } = editor.state.selection;
    editor.chain().focus().deleteRange({ from: $from.start(), to: $from.end() }).run();
    item[2]();
  };
  const draw = () => {
    box.replaceChildren(...shown.map((item, i) => {
      const b = el("button", { type: "button", role: "option", ariaSelected: String(i === at), tabIndex: -1 }, item[0]);
      if (item[1]) b.append(el("span", { textContent: item[1] }));
      b.addEventListener("mousedown", (e) => { e.preventDefault(); choose(item); });
      return b;
    }));
    if (!shown.length) box.append(el("p", { textContent: "Nothing by that name" }));
    box.children[at]?.scrollIntoView({ block: "nearest" });
  };
  const look = () => {
    const q = query();
    if (q === null) { dismissed = false; hide(); return; }
    if (dismissed || !editor.isFocused) return;
    if (!snippets) {
      snippets = [];
      fetch("/snippets.json").then((r) => (r.ok ? r.json() : [])).then((list) => {
        snippets = list.map((s) => [s.name, "Snippet", () => put(s.body)]);
        if (!box.hidden) look();
      }).catch(() => {});
    }
    shown = [...items, ...snippets].filter(([name]) => name.toLowerCase().includes(q.trim()));
    at = 0;
    box.hidden = false;
    draw();
    const line = editor.view.coordsAtPos(editor.state.selection.from), frame = mount.getBoundingClientRect();
    const below = line.bottom + box.offsetHeight + 12 < window.innerHeight || line.top < box.offsetHeight + 12;
    // Positions set through the style object are allowed by the page's policy.
    box.style.top = `${(below ? line.bottom + 6 : line.top - box.offsetHeight - 6) - frame.top}px`;
    box.style.left = `${Math.max(0, Math.min(line.left - frame.left, frame.width - box.offsetWidth))}px`;
  };
  return {
    look, hide,
    forget: () => { snippets = null; },
    open: () => {
      const { $from } = editor.state.selection;
      const free = $from.parent.type.name === "paragraph" && $from.depth === 1 && !$from.parent.content.size;
      if (free) editor.chain().focus().insertContent("/").run();
      else editor.chain().focus().insertContentAt($from.depth ? $from.after(1) : editor.state.selection.to, { type: "paragraph", content: [{ type: "text", text: "/" }] }, { updateSelection: true }).run();
    },
    key: (e) => {
      if (box.hidden) return false;
      if (e.key === "Escape") { dismissed = true; hide(); return true; }
      if ((e.key === "ArrowDown" || e.key === "ArrowUp") && shown.length) {
        at = (at + (e.key === "ArrowDown" ? 1 : shown.length - 1)) % shown.length;
        draw();
        return true;
      }
      if (e.key === "Enter" && shown[at]) { choose(shown[at]); return true; }
      return false;
    },
  };
}

// ---- beside the text --------------------------------------------------------
// Times are kept in UTC; show and read them in the writer's own time.
function setUpTimes() {
  const pad = (n) => String(n).padStart(2, "0");
  for (const t of document.querySelectorAll("time.localtime")) {
    t.textContent = new Date(t.dateTime).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
  }
  const zone = $("#zone"), field = $('input[name="at"]');
  if (!zone || !field) return;
  zone.value = Intl.DateTimeFormat().resolvedOptions().timeZone || "";
  if (zone.value) $("#zonename").textContent = `(${zone.value.replaceAll("_", " ")})`;
  const planned = $("#later time")?.dateTime;
  const d = planned ? new Date(planned) : new Date(Date.now() + 3600e3);
  if (!planned) d.setMinutes(0);
  field.value = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

// The Files page: choose or drop files, and see them in the list.
function setUpFiles() {
  const box = $("#files");
  if (!box) return;
  const max = Number(box.dataset.max);
  const add = async (list) => {
    let added = 0;
    for (const f of list) {
      if (f.size > max) { status(`${f.name} is too large`, true); continue; }
      if (!await uploadFile(f)) return;
      added++;
    }
    if (added) window.location.assign("/files");
  };
  const pick = el("button", { type: "button", className: "pill hot", textContent: "Add files" });
  pick.addEventListener("click", () => chooseFile(add, true, ""));
  box.prepend(pick, el("span", { className: "hint", textContent: "or drop them here" }));
  box.addEventListener("dragover", (e) => { e.preventDefault(); box.classList.add("over"); });
  box.addEventListener("dragleave", () => box.classList.remove("over"));
  box.addEventListener("drop", (e) => { e.preventDefault(); box.classList.remove("over"); add([...e.dataTransfer.files]); });
}

function setUpSocialPicture() {
  const field = $("#social");
  if (!field) return;
  const pick = el("button", { type: "button", className: "pill", textContent: "Upload" });
  pick.addEventListener("click", () => chooseFile(async (f) => {
    const url = await upload(f);
    if (url) { field.value = url; changed(); }
  }));
  field.closest("label").after(pick);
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
setUpTimes();
setUpSocialPicture();
setUpFiles();

// Say who else has this post open, and if there is a newer version already.
function setUpOthers() {
  const note = $("#others");
  const base = $('#write input[name="base"]')?.value;
  if (!note || !base) return;
  const post = $("#write").getAttribute("action"); // this page may be the answer to something else
  const ask = async () => {
    if (document.hidden) return;
    try {
      const res = await fetch(`${post}/here`, { method: "POST", body: new URLSearchParams({ csrf, base }) });
      if (!res.ok || !res.headers.get("Content-Type")?.includes("json")) return;
      const { others, newer } = await res.json();
      const names = (others || []).join(", ");
      const text = [names && `${names} ${others.length > 1 ? "have" : "has"} this post open too.`,
        newer && "There is a newer version. Open the post again before you change it."].filter(Boolean).join(" ");
      if (note.textContent !== text) note.textContent = text;
      note.hidden = !text;
    } catch { /* offline: ask again later */ }
  };
  ask();
  setInterval(ask, 20000);
  document.addEventListener("visibilitychange", ask);
}

setUpOthers();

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
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "p" && !e.shiftKey && !e.altKey) {
      e.preventDefault();
      form.requestSubmit($('button[value="preview"]'));
    }
  });
}
