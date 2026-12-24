// Types for servera.ts, written by `servera config init`. Keep this file next to servera.ts
// (or anywhere your tsconfig includes) for completion and type checking. Regenerate it with
// `servera config init --types-only` after upgrading the CLI.

declare module "servera/config" {
  /** A value Servera resolves at deploy time, e.g. "${{Postgres.DATABASE_URL}}". */
  type Reference = `\${{${string}}}`;
  type VariableValue = string;

  interface RepoSource {
    /** owner/name on GitHub, or the clone URL of any Git server (GitLab, Gitea, Forgejo). */
    repo: string;
    branch?: string;
    /** Subdirectory of a monorepo. */
    rootDir?: string;
    /** Only deploy when files matching these globs change. */
    watchPaths?: string[];
    /** Deploy on every push (default true). */
    autoDeploy?: boolean;
  }

  interface ImageSource {
    /** A Docker image, e.g. "nginx:1.27". */
    image: string;
  }

  /** An HTTP request sent on deploy.cronSchedule, instead of code that runs. */
  interface RequestSource {
    /** The URL, the headers and the body may hold "${{KEY}}": one of the service's variables. */
    request: {
      url: string;
      /** Default: GET. */
      method?: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
      /** Each as "Name: value". */
      headers?: string[];
      body?: string;
      /** How often a request that failed is sent again (0–10, default 0): after 1 second, then 2, 4…, unless a busy server's Retry-After says when. None is planned once 10 minutes have passed. */
      retries?: number;
      /** Seconds each try may take (default 30). */
      timeoutSeconds?: number;
    };
  }

  interface BuildOptions {
    /**
     * Default: the Dockerfile at the root if there is one, otherwise Railpack. "static" serves a
     * directory of files with Caddy, without a build step.
     */
    builder?: "railpack" | "dockerfile" | "static";
    buildCommand?: string;
    dockerfilePath?: string;
    /**
     * static: the directory to serve, relative to the root directory. Default: "public" when the
     * source has it, otherwise the root directory ("." asks for the root directory). Letters,
     * digits and . _ - @ + ~ / only.
     */
    staticDir?: string;
    /** static: answer paths with no file with index.html, for single-page apps (default false). */
    spaFallback?: boolean;
    /**
     * Build a repository or an upload on a build server instead of the server it runs on (default
     * false). Fails when there is none. Nothing changes for what is not built.
     */
    buildServer?: boolean;
  }

  interface DeployOptions {
    startCommand?: string;
    /** Run as this user instead of the image's own: a name or UID, with an optional :group. */
    user?: string;
    /** Start in this absolute directory instead of the image's own. */
    workingDir?: string;
    /** Size of /dev/shm in MB, for browsers and others that share memory (default 64). */
    shmSizeMB?: number;
    /** Runs once per deployment before traffic switches, e.g. migrations. */
    preDeployCommand?: string;
    healthcheckPath?: string;
    /** Instead of a path: a one-line command run in the container; exit 0 is healthy. */
    healthcheckCommand?: string;
    /** Seconds (default 300). */
    healthcheckTimeout?: number;
    /** Keep checking after deploy, and restart a replica that stops answering (needs a path or command). */
    liveness?: boolean;
    restartPolicy?: "on-failure" | "always" | "never";
    maxRestarts?: number;
    /** 1–50 (services with a volume run one replica). */
    replicas?: number;
    /** Run as a cron job (UTC) instead of a long-running service. */
    cronSchedule?: string;
    resources?: { cpus?: number; memoryMB?: number };
    /** Seconds a stopping replica has between SIGTERM and SIGKILL (default 10, at least 10). */
    drainSeconds?: number;
    /** Seconds the previous deployment keeps running after the new one is live (default: drainSeconds). */
    overlapSeconds?: number;
    /** Open the most visited pages on a new version before it goes live, and keep the one before when a page is broken (default true). */
    pageCheck?: boolean;
  }

  interface Domain {
    /** A custom hostname; omit with generated: true. */
    hostname?: string;
    /** The <service>-<project>.<base domain> address. */
    generated?: boolean;
    /** Port inside the service (default: the service's port). */
    port?: number;
  }

  interface ServiceOptions {
    source?: RepoSource | ImageSource | RequestSource;
    build?: BuildOptions;
    deploy?: DeployOptions;
    networking?: { port?: number };
    variables?: Record<string, VariableValue>;
    /** "generated", a hostname, or a Domain. */
    domains?: Array<"generated" | string | Domain>;
    /** Mount paths of persistent volumes. Volumes are never deleted by `config apply`. */
    volumes?: string[];
    /** Application ports to expose on public TCP ports. */
    tcpProxies?: number[];
  }

  interface DatabaseOptions extends Omit<ServiceOptions, "source" | "build"> {
    backup?: { schedule?: string; retentionDays?: number; pitr?: boolean; pitrDays?: number };
    /** Postgres: the major version a new database runs ("18" by default). An existing database keeps its own. */
    version?: "16" | "17" | "18";
    /**
     * Postgres: the extensions the database must have, e.g. ["vector", "postgis", "pg_cron"]. Ones that
     * load at start are added to the start command; Servera creates the missing ones after each deploy.
     */
    extensions?: string[];
    /** Expose the database on a public TCP port (adds *_PUBLIC_URL). */
    tcpProxy?: boolean;
  }

  type RedisOptions = Omit<DatabaseOptions, "version" | "extensions"> &
    (
      | {
          /** Valkey, the BSD-licensed fork (the default), from its bundle with JSON, Search and Bloom. */
          engine?: "valkey";
          /** The Valkey major a new database runs ("9" by default). An existing database keeps its own. */
          version?: "9" | "8";
        }
      | {
          /** Redis's official image (AGPLv3), with Search, JSON, time series and vector sets built in. */
          engine: "redis";
          /** The Redis series a new database runs ("8.2", supported until 2030, by default). */
          version?: "8.2" | "8.12";
        }
    );

  interface MySQLOptions extends Omit<DatabaseOptions, "version" | "extensions"> {
    /** The MySQL LTS release a new database runs ("9.7" by default). A newer one is an upgrade in place; there is no way back. */
    version?: "9.7" | "8.4";
  }

  interface MariaDBOptions extends Omit<DatabaseOptions, "version" | "extensions"> {
    /** The MariaDB LTS release a new database runs ("12.3" by default). A newer one is an upgrade in place; there is no way back. */
    version?: "12.3" | "11.8" | "11.4" | "10.11";
  }

  interface MongoOptions extends Omit<DatabaseOptions, "version" | "extensions"> {
    /** The MongoDB release a new database runs ("9.0" by default). An existing database keeps its own; a newer one is an upgrade in place. */
    version?: "9.0" | "8.3" | "8.0" | "7.0";
  }

  interface Service {
    readonly name: string;
    /** Reference one of this service's variables, e.g. db.ref("DATABASE_URL"). */
    ref(variable: string): Reference;
    /** The service's private hostname inside the environment. */
    readonly privateDomain: Reference;
  }

  interface Config {
    /** The project's name (it must exist: create it with `servera init` first). */
    project: string;
    sharedVariables?: Record<string, VariableValue>;
    services: Service[];
  }

  interface Context {
    /** The environment being planned or applied, e.g. "production". */
    environment: string;
  }

  function defineConfig(config: Config | ((ctx: Context) => Config)): Config | ((ctx: Context) => Config);
  function service(name: string, options?: ServiceOptions): Service;
  function postgres(name?: string | DatabaseOptions, options?: DatabaseOptions): Service;
  function mysql(name?: string | MySQLOptions, options?: MySQLOptions): Service;
  function mariadb(name?: string | MariaDBOptions, options?: MariaDBOptions): Service;
  function redis(name?: string | RedisOptions, options?: RedisOptions): Service;
  function mongo(name?: string | MongoOptions, options?: MongoOptions): Service;
  /** Reference a shared variable of the environment. */
  function shared(variable: string): Reference;
  /** Read a secret from the environment of `servera config plan/apply` (e.g. a CI secret). */
  function secret(name: string): string;
}
