// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { packageVersionFiles } from "./.github/scripts/pkg.ts";

for (const fail of [false, true]) {
  Deno.test({
    name: `build preserves legacy binaries and cleans workspaces on ${
      fail ? "failure" : "success"
    }`,
    ignore: Deno.build.os === "windows",
    async fn() {
      const root = await Deno.makeTempDir();
      try {
        for (const path of ["cli/meta/version.go", ...packageVersionFiles]) {
          const dest = join(root, path);
          await Deno.mkdir(dirname(dest), { recursive: true });
          await Deno.copyFile(new URL(path, import.meta.url), dest);
        }
        const buildDir = join(root, "build");
        await Deno.mkdir(buildDir);
        const legacy = join(buildDir, "zvm-linux-386");
        await Deno.writeTextFile(legacy, "legacy binary");

        const toolsDir = join(root, "tools");
        await Deno.mkdir(toolsDir);
        const fakeGo = join(toolsDir, "go");
        await Deno.writeTextFile(
          fakeGo,
          `#!/bin/sh
while [ "$#" -gt 0 ]; do
  if [ "$1" = "-o" ]; then
    shift
    printf 'test binary' > "$1" || exit 1
    exit ${fail ? 1 : 0}
  fi
  shift
done
exit 2
`,
        );
        await Deno.chmod(fakeGo, 0o755);
        const runBuild = (TZ: string) =>
          new Deno.Command(Deno.execPath(), {
            args: [
              "run",
              "-A",
              "--cached-only",
              "--config",
              fileURLToPath(new URL("deno.jsonc", import.meta.url)),
              fileURLToPath(new URL("build.ts", import.meta.url)),
            ],
            cwd: root,
            env: { PATH: toolsDir, TZ },
            stdout: "piped",
            stderr: "piped",
          }).output();
        const result = await runBuild("UTC");
        if (result.code !== (fail ? 1 : 0)) {
          throw new Error(new TextDecoder().decode(result.stderr));
        }
        if (await Deno.readTextFile(legacy) !== "legacy binary") {
          throw new Error("build overwrote a legacy binary");
        }
        const entries = Array.from(Deno.readDirSync(buildDir));
        if (entries.some((entry) => entry.isDirectory)) {
          throw new Error("build left temporary workspaces behind");
        }
        if (!fail) {
          const tarPath = join(buildDir, "zvm-linux-386.tar");
          const zipPath = join(buildDir, "zvm-windows-amd64.zip");
          const tar = await Deno.readFile(tarPath);
          const zip = await Deno.readFile(zipPath);
          const mtime = new TextDecoder().decode(tar.subarray(136, 148))
            .replace(/\0/g, "").trim();
          if (!/^0+$/.test(mtime)) throw new Error("TAR mtime was not zero");
          const zipHeader = new DataView(zip.buffer, zip.byteOffset);
          if (
            zipHeader.getUint16(10, true) !== 0 ||
            zipHeader.getUint16(12, true) !== 0x21
          ) throw new Error("ZIP did not use 1980-01-01 00:00:00");

          const rerun = await runBuild("Pacific/Honolulu");
          if (rerun.code !== 0) {
            throw new Error(new TextDecoder().decode(rerun.stderr));
          }
          for (
            const [path, before] of [[tarPath, tar], [zipPath, zip]] as const
          ) {
            const after = await Deno.readFile(path);
            if (
              before.length !== after.length ||
              before.some((byte, i) => byte !== after[i])
            ) throw new Error(`archive changed across time zones: ${path}`);
          }
        }
      } finally {
        await Deno.remove(root, { recursive: true });
      }
    },
  });
}
