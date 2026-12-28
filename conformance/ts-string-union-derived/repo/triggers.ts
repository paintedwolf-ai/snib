export const TRIGGERS = [
  { id: "message" },
  { id: "done" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
