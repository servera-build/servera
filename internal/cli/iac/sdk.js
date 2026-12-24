// The "servera/config" module available to servera.ts files. It runs inside the CLI's
// embedded JavaScript engine (no Node.js, no file system, no network) and turns the
// configuration into the servera.json document that `servera config plan/apply` uses.

const SERVICE = "__serveraService";

class Service {
  constructor(name, template, options) {
    if (typeof name !== "string" || !name.trim()) throw new Error("a service needs a name");
    this[SERVICE] = true;
    this.name = name.trim();
    this.template = template;
    this.options = options || {};
  }

  /** A reference to one of this service's variables, resolved by Servera at deploy time. */
  ref(variable) {
    if (typeof variable !== "string" || !/^[A-Za-z_][A-Za-z0-9_]*$/.test(variable)) {
      throw new Error(`invalid variable name ${JSON.stringify(variable)}`);
    }
    return "${{" + this.name + "." + variable + "}}";
  }

  /** The service's private hostname (reachable from other services of the environment). */
  get privateDomain() {
    return this.ref("SERVERA_PRIVATE_DOMAIN");
  }
}

export function service(name, options) {
  return new Service(name, "", options);
}

function database(template, defaultName) {
  return (nameOrOptions, options) => {
    if (typeof nameOrOptions === "object" && nameOrOptions !== null) return new Service(defaultName, template, nameOrOptions);
    return new Service(nameOrOptions || defaultName, template, options);
  };
}

export const postgres = database("postgres", "Postgres");
export const mysql = database("mysql", "MySQL");
export const mariadb = database("mariadb", "MariaDB");
/** Redis: Valkey's bundle by default, or Redis's official image with { engine: "redis" }. */
export function redis(nameOrOptions, options) {
  const o = (typeof nameOrOptions === "object" && nameOrOptions !== null ? nameOrOptions : options) || {};
  if (o.engine !== undefined && o.engine !== "valkey" && o.engine !== "redis") throw new Error(`engine must be "valkey" or "redis", not ${JSON.stringify(o.engine)}`);
  return database(o.engine === "redis" ? "redis" : "valkey", "Redis")(nameOrOptions, options);
}
export const mongo = database("mongo", "MongoDB");

/** A reference to a shared variable of the environment. */
export function shared(variable) {
  return "${{shared." + variable + "}}";
}

/**
 * A secret read from the environment of the machine running `servera config apply` (for
 * example a CI secret). It never has to be written into the file.
 */
export function secret(name) {
  const value = __servera.env(name);
  if (value === undefined || value === null) {
    throw new Error(`secret(${JSON.stringify(name)}): set ${name} in the environment of servera config plan/apply`);
  }
  return value;
}

export function defineConfig(config) {
  return config;
}

// ---- conversion to the servera.json document ---------------------------------------------------

function clean(obj) {
  if (Array.isArray(obj)) return obj.map(clean);
  if (obj === null || typeof obj !== "object") return obj;
  const out = {};
  for (const [k, v] of Object.entries(obj)) {
    if (v !== undefined) out[k] = clean(v);
  }
  return out;
}

const DEFAULT_PORTS = { postgres: 5432, mysql: 3306, mariadb: 3306, valkey: 6379, redis: 6379, mongo: 27017 };

function toDocService(s) {
  const o = s.options;
  const known = ["source", "build", "deploy", "networking", "backup", "variables", "domains", "volumes", "tcpProxies", "tcpProxy", "version", "extensions", "engine"];
  for (const k of Object.keys(o)) {
    if (!known.includes(k)) throw new Error(`${s.name}: unknown option "${k}" (one of ${known.join(", ")})`);
  }
  const config = {};
  if (o.source) {
    if (s.template) throw new Error(`${s.name}: databases get their image from the template; remove "source"`);
    if (o.source.request && (o.source.image || o.source.repo)) throw new Error(`${s.name}: source has "request" beside ${o.source.image ? '"image"' : '"repo"'}; keep one`);
    if (o.source.image) config.source = { type: "image", image: o.source.image };
    else if (o.source.repo) {
      config.source = { type: "repo", repo: o.source.repo, branch: o.source.branch, rootDir: o.source.rootDir, watchPaths: o.source.watchPaths, autoDeploy: o.source.autoDeploy !== false };
    } else if (o.source.request) config.source = { type: "http", request: o.source.request };
    else throw new Error(`${s.name}: source needs "repo", "image" or "request"`);
  }
  for (const k of ["build", "deploy", "networking", "backup"]) if (o[k]) config[k] = o[k];
  if (o.extensions) {
    if (s.template !== "postgres") throw new Error(`${s.name}: extensions are for Postgres databases`);
    config.database = { extensions: [...o.extensions].sort() };
  }
  if (o.version !== undefined) {
    const offered = { postgres: ["18", "17", "16"], valkey: ["9", "8"], redis: ["8.2", "8.12"], mysql: ["9.7", "8.4"], mariadb: ["12.3", "11.8", "11.4", "10.11"], mongo: ["9.0", "8.3", "8.0", "7.0"] }[s.template];
    if (!offered) throw new Error(`${s.name}: version is for databases`);
    if (!offered.includes(String(o.version))) throw new Error(`${s.name}: version ${o.version} is not offered; choose ${offered.join(", ")}`);
  }

  const domains = (o.domains || []).map((d) => {
    if (typeof d === "string") return d === "generated" ? { generated: true } : { hostname: d };
    return { hostname: d.hostname, generated: d.generated, port: d.port };
  });
  let tcpProxies = o.tcpProxies ? [...o.tcpProxies] : undefined;
  if (o.tcpProxy === true) {
    const port = DEFAULT_PORTS[s.template] || (o.networking && o.networking.port);
    if (!port) throw new Error(`${s.name}: tcpProxy: true needs a database or networking.port; use tcpProxies: [port]`);
    tcpProxies = [...(tcpProxies || []), port];
  }
  return clean({
    template: s.template || undefined,
    version: o.version !== undefined ? String(o.version) : undefined,
    config: Object.keys(config).length ? config : undefined,
    variables: o.variables,
    domains: domains.length ? domains : undefined,
    volumes: o.volumes,
    tcpProxies,
  });
}

export function __toDocument(exported, environment) {
  let config = exported;
  if (typeof config === "function") config = config({ environment });
  if (!config || typeof config !== "object") throw new Error("servera.ts must `export default defineConfig({...})`");
  if (typeof config.project !== "string" || !config.project) throw new Error('the config needs a "project" name');
  const services = {};
  for (const s of config.services || []) {
    if (!s || !s[SERVICE]) throw new Error("services must be created with service(), postgres(), mysql(), mariadb(), redis() or mongo()");
    if (services[s.name]) throw new Error(`service "${s.name}" is defined twice`);
    services[s.name] = toDocService(s);
  }
  return clean({
    project: config.project,
    environment,
    sharedVariables: config.sharedVariables,
    services,
  });
}
