export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "timer", label: "Timer" },
  { id: "done", label: "Finished" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
