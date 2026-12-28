function freeze<T>(x: T): T { return x; }
export const ITEMS = freeze(["a", "b"] as const);
