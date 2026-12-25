// Lists with a box to tick: "- [ ] to do" and "- [x] done". The box itself comes
// from the list package; reading Markdown is ours, because the package takes an
// item's second line for a paragraph of its own.
import { InputRule } from "@tiptap/core";
import { TaskItem, TaskList } from "@tiptap/extension-list";

const box = /^\s*[-+*]\s+\[([ xX])\](?:\s|$)/;

const Tasks = TaskList.extend({
  priority: 101, // asked before the bulleted list, which reads the same lines
  markdownTokenName: "list",
  markdownTokenizer: null, // undefined would bring back the one of the package
  parseMarkdown(token, h) {
    if (token.type !== "list" || token.ordered || !token.items.some((item) => box.test(item.raw))) return [];
    // Items with and without a box can share a list in Markdown, but not here.
    const runs = [];
    for (const item of token.items) {
      const task = box.test(item.raw);
      if (runs.at(-1)?.task !== task) runs.push({ task, items: [] });
      runs.at(-1).items.push(item);
    }
    return runs.flatMap(({ task, items }) => {
      if (!task) return h.parseChildren([{ ...token, items }]);
      return h.createNode("taskList", undefined, items.map((item) => {
        // An item with only a box is not a task to the parser: its box is text.
        const tokens = /^\[[ xX]\]$/.test(item.text.trim()) ? [] : item.tokens.filter((t) => t.type !== "checkbox");
        const [{ content }] = h.parseChildren([{ ...item, tokens }]);
        return h.createNode("taskItem", { checked: box.exec(item.raw)[1] !== " " }, content);
      }));
    });
  },
});

const Task = TaskItem.extend({
  content: "paragraph block*",
  // "[ ] " begins a list, also after "- " has already begun one.
  addInputRules() {
    return [new InputRule({
      find: /^\[([ xX]?)\]\s$/,
      handler: ({ range, match, chain, state }) => {
        if (state.selection.$from.parent.type.name !== "paragraph" || this.editor.isActive("taskItem")) return null;
        chain().deleteRange(range).toggleTaskList().updateAttributes("taskItem", { checked: /x/i.test(match[1]) }).run();
        return undefined;
      },
    })];
  },
}).configure({ a11y: { checkboxLabel: (node) => `Done: ${node.firstChild?.textContent || "nothing written yet"}` } });

// Lists copied from a page of ours or a code host have a box in each item.
export function pastedTasks(html) {
  if (!/type=["']?checkbox/i.test(html)) return html;
  const doc = new DOMParser().parseFromString(html, "text/html");
  for (const input of doc.querySelectorAll("ul > li input[type=checkbox]")) {
    const item = input.closest("li");
    item.dataset.type = "taskItem";
    item.dataset.checked = String(input.hasAttribute("checked"));
    input.remove();
  }
  for (const list of doc.querySelectorAll("ul")) {
    if (list.children.length && [...list.children].every((li) => li.dataset.type === "taskItem")) list.dataset.type = "taskList";
    else for (const li of list.children) delete li.dataset.type;
  }
  return doc.body.innerHTML;
}

export const tasks = [Tasks, Task];
