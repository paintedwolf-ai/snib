const TAB = { general: "general", editor: "editor" } as const;
export const MENU = ([
  { id: TAB.general },
  { id: TAB.editor },
  { id: "extra" },
] as const) satisfies readonly { readonly id: string }[];
