export const TRIGGERS = [
  { id: "message", label: "New message" },
  { id: "extra", label: "Extra" },
] as const;

export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
