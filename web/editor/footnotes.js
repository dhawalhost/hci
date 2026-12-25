// Footnotes: "[^1]" in the text, and "[^1]: the note" in a paragraph of its own.
// Readers see numbers in the order of the text, so that is what is shown here.
import { Extension, InputRule, Node } from "@tiptap/core";
import { Plugin, TextSelection } from "@tiptap/pm/state";
import { Decoration, DecorationSet } from "@tiptap/pm/view";

// uses finds the notes, the places that mention them, and the readers' numbers.
function uses(doc) {
  const notes = new Map(), mentions = [], numbers = new Map();
  doc.descendants((node, pos, parent) => {
    if (node.type.name === "footnote" && !notes.has(node.attrs.id)) notes.set(node.attrs.id, { node, pos });
    if (node.type.name === "footnoteRef") mentions.push({ id: node.attrs.id, pos, within: parent.type.name === "footnote" ? parent.attrs.id : null });
  });
  const count = (within) => {
    for (const m of mentions) {
      if (m.within !== within || numbers.has(m.id) || !notes.has(m.id)) continue;
      numbers.set(m.id, numbers.size + 1);
      if (within !== null) count(m.id);
    }
  };
  count(null);
  for (const id of [...numbers.keys()]) count(id);
  return { notes, mentions, numbers };
}

// Below the other notes, or at the end but above an empty last line.
function placeForNote(doc, cursor) {
  let after = null;
  doc.forEach((node, pos) => { if (node.type.name === "footnote") after = pos + node.nodeSize; });
  if (after !== null) return after;
  const last = doc.lastChild, end = doc.content.size;
  const spare = last.type.name === "paragraph" && !last.content.size && cursor < end - last.nodeSize;
  return spare ? end - last.nodeSize : end;
}

export const canAddFootnote = ({ state }) => {
  const { $from, $to } = state.selection;
  return $to.parent.type.name !== "footnote" && $from.parent.inlineContent && $to.parent.canReplaceWith($to.index(), $to.index(), state.schema.nodes.footnoteRef);
};

export function addFootnote(editor) {
  if (!canAddFootnote(editor)) return false;
  const { state, view } = editor, { footnote, footnoteRef } = state.schema.nodes, at = state.selection.to;
  const { notes, mentions } = uses(state.doc);
  const id = String(1 + Math.max(0, ...[...notes.keys(), ...mentions.map((m) => m.id)].filter((x) => /^\d{1,6}$/.test(x)).map(Number)));
  const place = placeForNote(state.doc, at);
  const tr = state.tr.insert(place, footnote.create({ id })).insert(at, footnoteRef.create({ id }));
  view.dispatch(tr.setSelection(TextSelection.create(tr.doc, place + 2)).scrollIntoView());
  view.focus();
  return true;
}

const FootnoteRef = Node.create({
  name: "footnoteRef",
  group: "inline",
  inline: true,
  atom: true,
  addAttributes() {
    return { id: { default: "", parseHTML: (e) => e.dataset.note, renderHTML: ({ id }) => ({ "data-note": id }) } };
  },
  parseHTML: () => [{ tag: "sup[data-note]" }],
  renderHTML: ({ node, HTMLAttributes }) => ["sup", HTMLAttributes, ["span", `[^${node.attrs.id}]`]],
  renderText: ({ node }) => `[^${node.attrs.id}]`,
  markdownTokenizer: {
    name: "footnoteRef",
    level: "inline",
    start: (src) => src.indexOf("[^"),
    tokenize: (src) => {
      const m = src.match(/^\[\^([^[\]\n]*[^[\]\s][^[\]\n]*)\]/);
      return m ? { type: "footnoteRef", raw: m[0], id: m[1] } : undefined;
    },
  },
  parseMarkdown: (token, h) => h.createNode("footnoteRef", { id: token.id }),
  renderMarkdown: (node) => `[^${node.attrs.id}]`,
  // "[^1]" can also be typed.
  addInputRules() {
    return [new InputRule({
      find: /\[\^(\d{1,6})\]$/,
      handler: ({ state, range, match }) => {
        const { footnote } = state.schema.nodes, id = match[1], { tr } = state;
        if (state.selection.$from.parent.type.name === "footnote") return null;
        if (!uses(state.doc).notes.has(id)) tr.insert(placeForNote(state.doc, range.to), footnote.create({ id }));
        tr.replaceWith(range.from, range.to, this.type.create({ id }));
        return undefined;
      },
    })];
  },
});

const Footnote = Node.create({
  name: "footnote",
  group: "block",
  content: "inline*",
  defining: true,
  isolating: true,
  addAttributes() {
    return { id: { default: "", parseHTML: (e) => e.dataset.footnote, renderHTML: ({ id }) => ({ "data-footnote": id }) } };
  },
  parseHTML: () => [{ tag: "div[data-footnote]" }],
  renderHTML: ({ HTMLAttributes }) => ["div", HTMLAttributes, 0],
  markdownTokenizer: {
    name: "footnote",
    level: "block",
    start: (src) => { const m = src.match(/\n\[\^[^[\]\n]+\]:/); return m ? m.index + 1 : -1; },
    tokenize: (src, _, h) => {
      const m = src.match(/^\[\^([^[\]\n]+)\]:[ \t]*/);
      if (!m) return undefined;
      const [first, ...rest] = src.slice(m[0].length).split("\n");
      const lines = [first];
      for (const line of rest) {
        if (!first.trim() || !line.trim() || /^\[\^[^[\]\n]+\]:/.test(line) || !h.isParagraphContinuation(line)) break;
        lines.push(line);
      }
      const text = lines.join("\n");
      return { type: "footnote", raw: m[0] + text, id: m[1], text };
    },
  },
  parseMarkdown: (token, h) => h.createNode("footnote", { id: token.id }, h.parseInline(h.tokenizeInline(token.text.trim()))),
  renderMarkdown: (node, h) => `[^${node.attrs.id}]: ${h.renderChildren(node.content || [])}`,

  addProseMirrorPlugins() {
    return [new Plugin({
      props: {
        decorations({ doc }) {
          const { notes, mentions, numbers } = uses(doc), found = [];
          for (const { id, pos } of mentions) {
            if (numbers.has(id)) found.push(Decoration.node(pos, pos + 1, { "data-number": String(numbers.get(id)), title: notes.get(id).node.textContent }));
          }
          for (const [id, { node, pos }] of notes) {
            found.push(Decoration.node(pos, pos + node.nodeSize, numbers.has(id) ? { "data-number": String(numbers.get(id)) } : { "data-unused": "" }));
          }
          return DecorationSet.create(doc, found);
        },
        // A click on the number opens the note.
        handleClickOn(view, _, node, __, ___, direct) {
          const note = direct && node.type.name === "footnoteRef" && uses(view.state.doc).notes.get(node.attrs.id);
          if (!note) return false;
          view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, note.pos + note.node.nodeSize - 1)).scrollIntoView());
          return true;
        },
      },
    })];
  },
});

// Apart from the node, for the same reason as the keys of tables.
const FootnoteKeys = Extension.create({
  name: "footnoteKeys",
  priority: 1001,
  addKeyboardShortcuts() {
    const { editor } = this;
    const here = () => { const { parent } = editor.state.selection.$from; return parent.type.name === "footnote" ? parent : null; };
    // Back to where the note is mentioned.
    const back = () => {
      const note = here();
      if (!note) return false;
      const mention = uses(editor.state.doc).mentions.find((m) => m.id === note.attrs.id);
      if (mention) editor.chain().setTextSelection(mention.pos + 1).scrollIntoView().run();
      return true;
    };
    return {
      "Mod-Alt-f": () => addFootnote(editor),
      Enter: back,
      // An empty note goes away, with the numbers that led to it.
      Backspace: () => {
        const note = here(), { state, view } = editor;
        if (!note || note.content.size) return false;
        const { mentions } = uses(state.doc), id = note.attrs.id, at = state.selection.$from.before(), { tr } = state;
        const gone = mentions.filter((m) => m.id === id);
        for (const { pos, size } of [...gone.map(({ pos }) => ({ pos, size: 1 })), { pos: at, size: note.nodeSize }].sort((a, b) => b.pos - a.pos)) tr.delete(pos, pos + size);
        if (gone.length) tr.setSelection(TextSelection.near(tr.doc.resolve(tr.mapping.map(gone[0].pos)), -1));
        view.dispatch(tr.scrollIntoView());
        return true;
      },
    };
  },
});

export const footnotes = [FootnoteKeys, FootnoteRef, Footnote];
