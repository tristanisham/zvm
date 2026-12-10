// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

import { dirname, join } from "node:path";
import {
  checkReleaseTag,
  packageVersionFiles,
  syncPackageVersions,
} from "./pkg.ts";

function assertEquals(actual: unknown, expected: unknown): void {
  if (JSON.stringify(actual) !== JSON.stringify(expected)) {
    throw new Error(
      `Values differ:\nactual: ${JSON.stringify(actual)}\nexpected: ${
        JSON.stringify(expected)
      }`,
    );
  }
}

async function fixture(): Promise<string> {
  const root = await Deno.makeTempDir();
  const files = new Map<string, string>([
    [
      join("cli", "meta", "version.go"),
      'package meta\n\nconst (\n\tVERSION = "v1.2.3"\n)\n',
    ],
    [
      "flake.nix",
      '{ packages.default = buildGoModule { pname = "zvm"; version = "0.1.0"; }; }\n',
    ],
    [
      join(".claude-plugin", "plugin.json"),
      '{\n  "name": "zvm",\n  "version": "0.1.0"\n}\n',
    ],
    [
      join(".claude-plugin", "marketplace.json"),
      '{\n  "plugins": [{ "name": "zvm", "version": "0.1.0" }]\n}\n',
    ],
    [
      join(".codex-plugin", "plugin.json"),
      '{\n  "name": "zvm",\n  "version": "0.1.0"\n}\n',
    ],
  ]);

  for (const [path, contents] of files) {
    const destination = join(root, path);
    await Deno.mkdir(dirname(destination), { recursive: true });
    await Deno.writeTextFile(destination, contents);
  }

  return root;
}

Deno.test("syncPackageVersions updates every distribution version", async () => {
  const root = await fixture();
  try {
    const result = await syncPackageVersions({ root });
    assertEquals(result.version, "1.2.3");
    assertEquals([...result.updated].sort(), [...packageVersionFiles].sort());

    for (const path of packageVersionFiles) {
      const contents = await Deno.readTextFile(join(root, path));
      if (!contents.includes('"1.2.3"')) {
        throw new Error(`${path} was not synchronized: ${contents}`);
      }
    }

    const secondRun = await syncPackageVersions({ root });
    assertEquals(secondRun.updated, []);
  } finally {
    await Deno.remove(root, { recursive: true });
  }
});

Deno.test("syncPackageVersions check reports drift without writing", async () => {
  const root = await fixture();
  try {
    let message = "";
    try {
      await syncPackageVersions({ root, check: true });
    } catch (error) {
      message = error instanceof Error ? error.message : String(error);
    }

    if (!message.includes("deno task pkg")) {
      throw new Error(`check did not report how to fix drift: ${message}`);
    }

    const flake = await Deno.readTextFile(join(root, "flake.nix"));
    if (!flake.includes('version = "0.1.0"')) {
      throw new Error("check mode modified flake.nix");
    }
  } finally {
    await Deno.remove(root, { recursive: true });
  }
});

async function runGit(cwd: string, ...args: string[]): Promise<void> {
  const { success, stderr } = await new Deno.Command("git", {
    args: [
      "-c",
      "user.name=zvm test",
      "-c",
      "user.email=test@example.invalid",
      "-c",
      "commit.gpgsign=false",
      "-c",
      "tag.gpgsign=false",
      ...args,
    ],
    cwd,
    stdout: "null",
    stderr: "piped",
  }).output();
  if (!success) {
    throw new Error(
      `git ${args.join(" ")}: ${new TextDecoder().decode(stderr)}`,
    );
  }
}

async function taggedFixture(...tags: string[]): Promise<string> {
  const root = await fixture();
  await runGit(root, "init", "-q");
  await runGit(root, "add", "-A");
  await runGit(root, "commit", "-q", "-m", "fixture");
  for (const tag of tags) await runGit(root, "tag", tag);
  return root;
}

async function releaseTagError(root: string): Promise<string> {
  try {
    await checkReleaseTag(root);
    return "";
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
}

for (
  const [name, tags, fails] of [
    ["an untagged commit", [], false],
    ["a matching tag", ["v1.2.3"], false],
    ["a non-release tag", ["nightly"], false],
    ["a matching tag beside another release tag", ["v1.2.2", "v1.2.3"], false],
    ["a mismatched release tag", ["v1.2.4"], true],
  ] as const
) {
  Deno.test(`checkReleaseTag ${fails ? "rejects" : "accepts"} ${name}`, async () => {
    const root = await taggedFixture(...tags);
    try {
      const message = await releaseTagError(root);
      if (fails) {
        if (!message.includes("v1.2.4") || !message.includes("v1.2.3")) {
          throw new Error(`expected a tag mismatch error, got: ${message}`);
        }
      } else if (message !== "") {
        throw new Error(`unexpected error: ${message}`);
      }
    } finally {
      await Deno.remove(root, { recursive: true });
    }
  });
}

Deno.test("checkReleaseTag ignores directories that are not a Git checkout", async () => {
  const root = await fixture();
  try {
    assertEquals(await releaseTagError(root), "");
  } finally {
    await Deno.remove(root, { recursive: true });
  }
});

Deno.test("checkReleaseTag ignores a tarball unpacked inside a tagged repository", async () => {
  const outer = await taggedFixture("v9.9.9");
  try {
    const source = await fixture();
    const inner = join(outer, "src", "zvm-1.2.3");
    await Deno.mkdir(dirname(inner), { recursive: true });
    await Deno.rename(source, inner);
    assertEquals(await releaseTagError(inner), "");
  } finally {
    await Deno.remove(outer, { recursive: true });
  }
});
