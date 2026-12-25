// Tables as Markdown has them: one header row, lines of text in the cells, and an
// alignment for each column. Nothing a "| a | b |" table cannot keep can be made.
import { Extension, Node, callOrReturn, getExtensionField } from "@tiptap/core";
import { Plugin, TextSelection } from "@tiptap/pm/state";
import {
  CellSelection, TableMap, addColumnAfter, addColumnBefore, addRowAfter, addRowBefore,
  deleteColumn, deleteRow, deleteTable, goToNextCell, isInTable, selectedRect, tableEditing,
} from "@tiptap/pm/tables";

export { addColumnAfter, addColumnBefore, addRowAfter, addRowBefore, deleteColumn, deleteRow, deleteTable, isInTable };

const sides = ["left", "center", "right"];
const side = (s) => (sides.includes(s) ? s : null);
const asked = (e) => side(e.getAttribute("align")) || side(/text-align:\s*(\w+)/.exec(e.getAttribute("style"))?.[1]);
const isTable = (node) => node.type.spec.tableRole === "table";

const cell = (name, tag, role) => Node.create({
  name,
  content: "(text | image | footnoteRef)*", // a line break would end the row
  isolating: true,
  tableRole: role,
  addAttributes() {
    return {
      align: { default: null, parseHTML: asked, renderHTML: ({ align }) => (align ? { align } : {}) },
      // The table package counts with these. Markdown has no merged cells.
      colspan: { default: 1, rendered: false, parseHTML: () => 1 },
      rowspan: { default: 1, rendered: false, parseHTML: () => 1 },
      colwidth: { default: null, rendered: false, parseHTML: () => null },
    };
  },
  parseHTML: () => [{ tag }],
  renderHTML: ({ HTMLAttributes }) => [tag, HTMLAttributes, 0],
});

const TableRow = Node.create({
  name: "tableRow",
  content: "(tableCell | tableHeader)+",
  tableRole: "row",
  parseHTML: () => [{ tag: "tr" }],
  renderHTML: () => ["tr", 0],
});

const Table = Node.create({
  name: "table",
  group: "block",
  content: "tableRow+",
  isolating: true,
  tableRole: "table",
  extendNodeSchema(extension) {
    return { tableRole: callOrReturn(getExtensionField(extension, "tableRole", { name: extension.name })) };
  },
  parseHTML: () => [{ tag: "table" }],
  renderHTML: () => ["table", ["tbody", 0]],

  parseMarkdown(token, h) {
    const row = (cells, type) => h.createNode("tableRow", undefined, cells.map((c, i) =>
      h.createNode(type, { align: side(token.align[i]) }, h.parseInline(c.tokens).filter((n) => n.type !== "hardBreak"))));
    return h.createNode("table", undefined, [row(token.header, "tableHeader"), ...token.rows.map((r) => row(r, "tableCell"))]);
  },
  renderMarkdown(node, h) {
    const line = (cells) => `| ${cells.join(" | ")} |`;
    const rows = node.content.map((r) => line(r.content.map((c) => h.renderChildren(c.content || []).replace(/\s*\n\s*/g, " ").trim().replaceAll("|", "\\|"))));
    const rule = { left: ":--", center: ":-:", right: "--:" };
    rows.splice(1, 0, line(node.content[0].content.map((c) => rule[c.attrs?.align] || "---")));
    return rows.join("\n");
  },

  addProseMirrorPlugins() {
    return [new Plugin({
      props: { handlePaste: pasteInCell, transformPastedHTML: flatCells },
      appendTransaction: (trs, _, state) => (trs.some((tr) => tr.docChanged) ? tidy(state) : null),
    }), tableEditing()];
  },
});

// Apart from the node: a node that comes before the paragraph is what an empty
// text begins with, and these keys must come before those of lists and line breaks.
const TableKeys = Extension.create({
  name: "tableKeys",
  priority: 1001,
  addKeyboardShortcuts() {
    const { editor } = this;
    const go = (command) => command(editor.state, editor.view.dispatch);
    const down = () => isInTable(editor.state) && nextLine(editor);
    return {
      Tab: () => isInTable(editor.state) && (go(goToNextCell(1)) || (go(addRowAfter) && go(goToNextCell(1)))),
      "Shift-Tab": () => isInTable(editor.state) && (go(goToNextCell(-1)) || true),
      Enter: down,
      "Shift-Enter": down,
      "Mod-Enter": down,
    };
  },
});

export const tables = [TableKeys, Table, TableRow, cell("tableHeader", "th", "header_cell"), cell("tableCell", "td", "cell")];

export function insertTable(editor) {
  const row = (type) => ({ type: "tableRow", content: [1, 2, 3].map(() => ({ type })) });
  const at = editor.state.selection.$from.before();
  editor.chain().focus().insertContent({ type: "table", content: [row("tableHeader"), row("tableCell"), row("tableCell")] }).run();
  let first = null;
  editor.state.doc.nodesBetween(at, Math.min(at + 4, editor.state.doc.content.size), (node, pos) => {
    if (first === null && node.type.name === "tableHeader") first = pos + 1;
  });
  if (first !== null) editor.commands.setTextSelection(first);
}

// Enter goes to the cell below, and from the last row to the text after the table.
function nextLine({ state, view }) {
  const { map, table, tableStart, left, bottom } = selectedRect(state);
  const tr = state.tr;
  if (bottom < map.height) {
    const pos = tableStart + map.map[bottom * map.width + left];
    tr.setSelection(TextSelection.create(tr.doc, pos + tr.doc.nodeAt(pos).nodeSize - 1));
  } else {
    const after = tableStart - 1 + table.nodeSize;
    if (tr.doc.nodeAt(after)?.type.name !== "paragraph") tr.insert(after, state.schema.nodes.paragraph.create());
    tr.setSelection(TextSelection.create(tr.doc, after + 1));
  }
  view.dispatch(tr.scrollIntoView());
  return true;
}

// Left, centre, right and left again, for every column that is selected.
export function alignColumn(state, dispatch) {
  if (!isInTable(state)) return false;
  const { map, table, tableStart, left, right } = selectedRect(state);
  const now = table.nodeAt(map.map[left]).attrs.align || "left";
  const next = sides[(sides.indexOf(now) + 1) % sides.length];
  const tr = state.tr;
  for (let row = 0; row < map.height; row++) {
    for (let col = left; col < right; col++) {
      const pos = map.map[row * map.width + col];
      tr.setNodeMarkup(tableStart + pos, null, { ...table.nodeAt(pos).attrs, align: next === "left" ? null : next });
    }
  }
  dispatch(tr);
  return true;
}

// The first row is the header and a column has one alignment, whatever was added,
// deleted or pasted.
function tidy(state) {
  const { tableHeader, tableCell } = state.schema.nodes;
  const tr = state.tr;
  state.doc.descendants((table, at) => {
    if (!isTable(table)) return !table.isTextblock;
    const map = TableMap.get(table);
    if (map.problems) return false; // the table package mends it first
    for (let col = 0; col < map.width; col++) {
      const cells = Array.from({ length: map.height }, (_, row) => map.map[row * map.width + col]);
      const align = cells.map((pos) => table.nodeAt(pos).attrs.align).find(Boolean) || null;
      cells.forEach((pos, row) => {
        const node = table.nodeAt(pos), type = row ? tableCell : tableHeader;
        if (node.type !== type || node.attrs.align !== align) tr.setNodeMarkup(at + 1 + pos, type, { ...node.attrs, align });
      });
    }
    return false;
  });
  return tr.docChanged ? tr : null;
}

// Several lines pasted into a cell become one.
function pasteInCell(view, _, slice) {
  const { state } = view, { selection, schema } = state;
  if (!isInTable(state) || selection instanceof CellSelection || !selection.$from.sameParent(selection.$to)) return false;
  const parts = [];
  let table = false;
  const collect = (parent) => {
    const line = [];
    parent.forEach((node) => {
      if (node.type.spec.tableRole) table = true;
      if (node.isText) line.push(schema.text(node.text.replace(/\s*\n\s*/g, " "), node.marks));
      else if (node.type.name === "hardBreak") line.push(schema.text(" "));
      else if (node.isInline) line.push(node);
      else collect(node);
    });
    if (line.length) parts.push(line);
  };
  collect(slice.content);
  if (table) return false;
  const nodes = parts.flatMap((line, i) => (i ? [schema.text(" "), ...line] : line));
  if (nodes.length) view.dispatch(state.tr.replaceWith(selection.from, selection.to, nodes).setMeta("paste", true).scrollIntoView());
  return true;
}

// Cells from other programs hold paragraphs, which would break the table apart.
function flatCells(html) {
  if (!/<t[dh]\b/i.test(html)) return html;
  const doc = new DOMParser().parseFromString(html, "text/html");
  for (const extra of doc.querySelectorAll("table caption, table colgroup, td table, th table")) extra.remove();
  for (const block of doc.querySelectorAll(":is(td, th) :is(p, div, br, li, ul, ol, h1, h2, h3, h4, h5, h6, blockquote, pre)")) {
    block.replaceWith(...(block.previousSibling ? [" "] : []), ...block.childNodes);
  }
  return doc.body.innerHTML;
}
