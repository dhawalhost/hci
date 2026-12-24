// The editor's only script. The textarea stays the source of truth and the form
// works without this file; this puts a rich editor on top of it.
import { Editor, Extension } from "@tiptap/core";
import StarterKit from "@tiptap/starter-kit";
import Image from "@tiptap/extension-image";
import { Markdown } from "@tiptap/markdown";
import { Plugin } from "@tiptap/pm/state";
import { Decoration, DecorationSet } from "@tiptap/pm/view";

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

function chooseFile(then, multiple = false) {
  const input = el("input", { type: "file", accept: "image/jpeg,image/png,image/gif,image/webp", multiple });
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
  "Add a block": "M12 5v14M5 12h14",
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

// ---- blocks ---------------------------------------------------------------
// A block is ordinary Markdown with a marker, so other places can still show it:
// "> [!TIP] Title" is a callout, [Go](address "button") a button. This draws them
// as blocks while they are written.
const markerText = /^\[!([A-Za-z]+)\]/;
const callouts = ["note", "tip", "important", "warning", "caution", "toggle", "email", "members", "visitors", "label", "previewend"];
const cards = { button: "Button", bookmark: "Link preview", embed: "Player", signup: "Sign-up form" };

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
    ],
    content: body.value,
    contentType: "markdown",
    editorProps: {
      attributes: { class: "prose", role: "textbox", "aria-label": "Text", "aria-multiline": "true" },
      handleKeyDown: (_, event) => menu.key(event),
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
    onUpdate: () => { body.value = unescapeMarkers(editor.getMarkdown()); changed(); },
    onBlur: () => menu.hide(),
    onTransaction: () => { mount.classList.toggle("empty", editor?.isEmpty ?? !body.value.trim()); refresh(); menu?.look(); },
  });

  const menu = slashMenu(editor, mount, insertPictures);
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
  const direct = new Set([link, describe, caption, wide, keep]);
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
    ["Keep", "Save the selected text as a snippet", keep, null, () => !editor.state.selection.empty && !onPicture()],
    null,
    ["↶", "Undo", (c) => c.undo()],
    ["↷", "Redo", (c) => c.redo()],
  ];
  const updates = [];
  for (const b of buttons) {
    if (!b) { toolbar.append(el("span", { className: "gap" })); continue; }
    const [label, title, action, active, visible] = b;
    const button = el("button", { type: "button", title, ariaLabel: title }, icons[title] ? icon(icons[title]) : label);
    button.addEventListener("click", () => (direct.has(action) || label === "Picture" || label === "+" ? action() : run(action)));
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

// ---- the "/" menu ---------------------------------------------------------
function slashMenu(editor, mount, insertPictures) {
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
    ["Bulleted list", "", () => editor.chain().focus().toggleBulletList().run()],
    ["Numbered list", "", () => editor.chain().focus().toggleOrderedList().run()],
    ["Quote", "", () => editor.chain().focus().toggleBlockquote().run()],
    ["Code block", "", () => editor.chain().focus().toggleCodeBlock().run()],
    ["Divider", "", () => editor.chain().focus().setHorizontalRule().run()],
    ["Note", "A callout for something extra", aside("NOTE", "What to know.")],
    ["Tip", "A callout for good advice", aside("TIP", "What helps.")],
    ["Warning", "A callout for a risk", aside("WARNING", "What can go wrong.")],
    ["Toggle", "Opens and closes", aside("TOGGLE", "Hidden until it is opened.")],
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
