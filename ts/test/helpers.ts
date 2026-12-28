import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const DEFAULT_TSCONFIG = JSON.stringify(
  {
    compilerOptions: {
      target: "ES2022",
      module: "NodeNext",
      moduleResolution: "NodeNext",
      strict: true,
      jsx: "preserve",
      noEmit: true,
    },
    include: ["**/*.ts", "**/*.tsx"],
  },
  null,
  2,
);

export async function withTempFixture<T>(
  files: Record<string, string>,
  fn: (dir: string) => Promise<T>,
  options?: { readonly includeTsconfig?: boolean },
): Promise<T> {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "snib-sp02-"));
  try {
    const includeTsconfig = options?.includeTsconfig ?? true;
    if (includeTsconfig && !("tsconfig.json" in files)) {
      fs.writeFileSync(path.join(dir, "tsconfig.json"), DEFAULT_TSCONFIG, "utf8");
    }
    for (const [rel, content] of Object.entries(files)) {
      const full = path.join(dir, rel);
      fs.mkdirSync(path.dirname(full), { recursive: true });
      fs.writeFileSync(full, content, "utf8");
    }
    return await fn(dir);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
}
