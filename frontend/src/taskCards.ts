// Finds the cards of the sidebar task list. The voice task list marks its links with the same attribute.

const cardSelector = "[data-testid='task-list'] [data-task-id]";

/** Returns the rendered cards in list order. */
export function taskCards(): HTMLElement[] {
  return Array.from(document.querySelectorAll<HTMLElement>(cardSelector));
}

/** Returns the task's rendered card. */
export function taskCard(id: string | undefined): HTMLElement | undefined {
  return taskCards().find((card) => card.dataset.taskId === id);
}

/** Reports whether the element itself is a card, not a control inside one. */
export function isTaskCard(el: Element): boolean {
  return el.matches(cardSelector);
}
