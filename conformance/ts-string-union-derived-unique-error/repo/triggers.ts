export const TRIGGERS = [{ id: "message" }] as const;
export type WaitTrigger = (typeof TRIGGERS)[number]["id"];
