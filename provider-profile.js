// Keep external provider nodes separate from the active subscription's inline nodes.
function main(config) {
  // Opt in via the private merge, for example x-node-autoselect-groups: ["Main"].
  // Never infer permission to attach providers from group type, rules or ordering.
  const key = "x-node-autoselect-groups";
  if (!Object.prototype.hasOwnProperty.call(config, key)) return config;
  const names = config[key];

  const regionProbeGroup = "CPA-region-probe";
  const dedicated = name => name.startsWith("CPA-exit-");
  if (!Array.isArray(names) || !names.length || new Set(names).size !== names.length ||
      names.some(name => typeof name !== "string" || !name.trim() || /[\r\n\0]/.test(name) ||
        name === regionProbeGroup || dedicated(name))) {
    throw new Error("Invalid x-node-autoselect-groups");
  }
  const groups = config["proxy-groups"];
  if (!Array.isArray(groups) || groups.some(group => !group || typeof group.name !== "string")) {
    throw new Error("Invalid proxy groups");
  }
  const primaryNames = new Set(names);
  primaryNames.add("GLOBAL");
  for (const name of primaryNames) {
    const selected = groups.filter(group => group.name === name);
    if (name === "GLOBAL" && !selected.length) continue;
    const group = selected[0];
    if (selected.length !== 1 || group.type !== "select" ||
        (group.use !== undefined && !Array.isArray(group.use)) ||
        (name === "GLOBAL" && group.proxies !== undefined && !Array.isArray(group.proxies))) {
      throw new Error("Expected one valid primary selector per configured name");
    }
  }

  const provider = "provider-primary";
  // The private profile merge supplies the provider, including its secret URL.
  if (!config["proxy-providers"] || !config["proxy-providers"][provider]) {
    throw new Error("Missing primary provider definition");
  }
  const newProvider = "provider-secondary";
  if (!config["proxy-providers"][newProvider]) {
    throw new Error("Missing secondary provider definition");
  }
  const providers = [provider, newProvider];

  // Native GLOBAL omits external-provider nodes in Mihomo 1.18.7.
  let global = groups.find(group => group.name === "GLOBAL");
  if (!global) {
    global = {
      name: "GLOBAL",
      type: "select",
      proxies: ["DIRECT", "REJECT"]
        .concat((config.proxies || []).map(proxy => proxy.name))
        .concat(groups.filter(group => group.name !== regionProbeGroup).map(group => group.name))
    };
    groups.push(global);
  }
  // The isolated diagnostic selector must never become a user traffic route.
  global.proxies = (global.proxies || []).filter(name => name !== regionProbeGroup);

  for (const group of groups) {
    if (primaryNames.has(group.name)) {
      group.use = Array.from(new Set((group.use || []).concat(providers)));
    }
    // Dedicated exits retain inline nodes and use only the secondary provider.
    if (dedicated(group.name)) {
      if (group["include-all"]) {
        delete group["include-all"];
        group["include-all-proxies"] = true;
      }
      group.use = [newProvider];
      delete group["include-all-providers"];
    }
  }
  config["proxy-groups"] = groups;
  return config;
}
