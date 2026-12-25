const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");
const context = {};
vm.createContext(context);
vm.runInContext(fs.readFileSync(path.join(__dirname, "provider-profile.js"), "utf8"), context);
const plain = value => JSON.parse(JSON.stringify(value));
const apply = fixture => plain(context.main(fixture));

function fixture() {
  return {
    "x-node-autoselect-groups": ["Main traffic", "Secondary route"],
    proxies: [{ name: "US-original", type: "vless" }],
    "proxy-providers": {
      existing: { type: "file", path: "./existing.yaml" },
      "provider-primary": {
        type: "http", url: "https://subscription.invalid/primary", interval: 3600,
        path: "./providers/provider-primary.yaml", proxy: "Main traffic",
        override: { "additional-prefix": "primary · " }
      },
      "provider-secondary": {
        type: "http", url: "https://subscription.invalid/secondary", interval: 3600,
        path: "./providers/provider-secondary.yaml"
      }
    },
    "proxy-groups": [
      { name: "Main traffic", type: "select", proxies: ["US-original"], use: ["existing"] },
      { name: "Secondary route", type: "select", proxies: ["US-original"] },
      { name: "CPA-exit-1", type: "select", "include-all": true, filter: "美国" },
      { name: "CPA-exit-2", type: "select", proxies: ["US-original"] },
      { name: "other", type: "select", proxies: ["US-original"] }
    ],
    listeners: [{ port: 7898, proxy: "CPA-exit-1" }],
    rules: ["MATCH,Main traffic"],
    "mixed-port": 7897
  };
}
const group = (config, name) => config["proxy-groups"].find(value => value.name === name);

test("primary selectors receive both providers without altering routes or credentials", () => {
  const original = fixture();
  const before = plain(original);
  const result = apply(original);
  for (const field of ["proxies", "listeners", "rules", "mixed-port", "proxy-providers"]) {
    assert.deepEqual(result[field], before[field]);
  }
  for (const name of ["Main traffic", "Secondary route", "GLOBAL"]) {
    assert(group(result, name).use.includes("provider-primary"));
    assert(group(result, name).use.includes("provider-secondary"));
  }
  assert(group(result, "Main traffic").use.includes("existing"));
  assert(group(result, "GLOBAL").proxies.includes("US-original"));
  assert(!group(result, "GLOBAL").proxies.includes("GLOBAL"));
  assert.deepEqual(group(result, "other"), group(before, "other"));
});

test("dedicated exits retain inline nodes and use only the secondary provider", () => {
  const original = fixture();
  group(original, "CPA-exit-1").use = ["provider-primary", "existing"];
  group(original, "CPA-exit-1")["include-all-providers"] = true;
  const result = apply(original);
  const exit = group(result, "CPA-exit-1");
  assert.equal(exit["include-all"], undefined);
  assert.equal(exit["include-all-proxies"], true);
  assert.equal(exit["include-all-providers"], undefined);
  assert.equal(exit.filter, "美国");
  for (const name of ["CPA-exit-1", "CPA-exit-2"]) {
    assert.deepEqual(group(result, name).use, ["provider-secondary"]);
  }
  assert.deepEqual(group(result, "CPA-exit-2").proxies, ["US-original"]);
});

test("reapplying the enhancement is idempotent and preserves existing GLOBAL", () => {
  const original = fixture();
  original["proxy-groups"].push({name: "GLOBAL", type: "select", proxies: ["DIRECT"], use: ["existing"]});
  const first = apply(original);
  assert.deepEqual(apply(plain(first)), first);
  assert.equal(first["proxy-groups"].filter(value => value.name === "GLOBAL").length, 1);
  assert.deepEqual(group(first, "GLOBAL").proxies, ["DIRECT"]);
  assert.deepEqual(group(first, "GLOBAL").use, ["existing", "provider-primary", "provider-secondary"]);
});

test("profiles without explicit opt-in are left untouched", () => {
  const original = fixture();
  delete original["x-node-autoselect-groups"];
  delete original["proxy-providers"];
  const before = plain(original);
  assert.equal(context.main(original), original);
  assert.deepEqual(original, before);
});

test("only the configured selectors and GLOBAL receive both providers", () => {
  const original = fixture();
  original["x-node-autoselect-groups"] = ["other", "GLOBAL"];
  const before = plain(original);
  const result = apply(original);
  for (const name of ["other", "GLOBAL"]) {
    assert.deepEqual(group(result, name).use, ["provider-primary", "provider-secondary"]);
  }
  for (const name of ["Main traffic", "Secondary route"]) {
    assert.deepEqual(group(result, name), group(before, name));
  }
});

test("invalid, ambiguous, protected or non-selectable groups fail before mutation", () => {
  for (const names of [null, "other", [], [1], [""], ["other", "other"], ["missing"],
    ["CPA-region-probe"], ["CPA-exit-1"], ["automatic"], ["duplicate"]]) {
    const original = fixture();
    original["proxy-groups"].push(
      {name: "CPA-region-probe", type: "select"}, {name: "automatic", type: "url-test"},
      {name: "duplicate", type: "select"}, {name: "duplicate", type: "select"}
    );
    original["x-node-autoselect-groups"] = names;
    const before = plain(original);
    assert.throws(() => context.main(original), /Invalid|Expected/);
    assert.deepEqual(original, before);
  }
});

test("missing provider definitions fail before routing", () => {
  for (const [name, error] of [["provider-primary", /Missing primary/], ["provider-secondary", /Missing secondary/]]) {
    const original = fixture();
    delete original["proxy-providers"][name];
    assert.throws(() => context.main(original), error);
    assert(!group(original, "GLOBAL"));
  }
});

test("the disabled edge provider is preserved as data but never newly attached", () => {
  const original = fixture();
  original["proxy-providers"]["provider-disabled"] = {type: "file", path: "./disabled-edge.yaml"};
  const before = plain(original);
  const result = apply(original);
  assert.deepEqual(result["proxy-providers"], before["proxy-providers"]);
  for (const name of ["Main traffic", "Secondary route", "GLOBAL", "CPA-exit-1", "CPA-exit-2"]) {
    assert(!group(result, name).use.includes("provider-disabled"));
  }
});

test("the diagnostic selector remains excluded from GLOBAL without rewriting it", () => {
  const original = fixture();
  const diagnostic = {name: "CPA-region-probe", type: "select", use: ["existing"]};
  original["proxy-groups"].push(diagnostic);
  original.listeners.push({name: "diagnostic", type: "http", port: 17996, proxy: diagnostic.name});
  const result = apply(original);
  assert(!group(result, "GLOBAL").proxies.includes(diagnostic.name));
  assert.deepEqual(group(result, diagnostic.name), diagnostic);
  assert.deepEqual(result.listeners, original.listeners);
  group(result, "GLOBAL").proxies.push(diagnostic.name);
  assert(!group(apply(result), "GLOBAL").proxies.includes(diagnostic.name));
});
