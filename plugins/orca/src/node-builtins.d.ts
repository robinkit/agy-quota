// 精简的 Node.js 内置模块类型声明，供无 node_modules / @types/node 环境下 `tsc -p .` 严格校验使用。

declare namespace NodeJS {
  interface Process {
    platform: string
    arch: string
    env: Record<string, string | undefined>
    cwd(): string
  }
  interface Timeout {
    unref?: () => void
  }
}

declare interface Buffer extends Uint8Array {
  toString(encoding?: 'utf8' | 'ascii' | 'hex' | 'base64', start?: number, end?: number): string
  subarray(begin?: number, end?: number): Buffer
  indexOf(value: number | string | Uint8Array, byteOffset?: number): number
}

declare const Buffer: {
  isBuffer(value: unknown): value is Buffer
  from(value: string | Uint8Array | readonly number[], encoding?: 'utf8' | 'ascii' | 'hex' | 'base64'): Buffer
  alloc(size: number): Buffer
  concat(list: readonly Uint8Array[], totalLength?: number): Buffer
  byteLength(value: string | Uint8Array, encoding?: 'utf8' | 'ascii' | 'base64'): number
}

declare const process: NodeJS.Process

declare module 'node:crypto' {
  export interface Hash {
    update(data: string | Uint8Array, inputEncoding?: 'utf8' | 'ascii' | 'hex' | 'base64'): Hash
    digest(encoding: 'hex' | 'base64'): string
  }
  export function createHash(algorithm: string): Hash
}

declare module 'node:fs' {
  export interface Stats {
    size: number
    mtime: Date
    mtimeMs: number
    isDirectory(): boolean
    isFile(): boolean
  }
  export interface Dirent {
    name: string
    isDirectory(): boolean
    isFile(): boolean
  }
  export function existsSync(path: string): boolean
  export function statSync(path: string): Stats
  export function readdirSync(path: string): string[]
  export function readdirSync(path: string, options: { withFileTypes: true }): Dirent[]
  export function readFileSync(path: string, encoding: 'utf8'): string
  export function readFileSync(path: string): Buffer
  export function writeFileSync(
    path: string,
    data: string | Uint8Array,
    options?: { encoding?: 'utf8'; mode?: number } | 'utf8'
  ): void
  export function appendFileSync(path: string, data: string | Uint8Array, encoding?: 'utf8'): void
  export function mkdirSync(path: string, options?: { recursive?: boolean; mode?: number }): string | undefined
  export function renameSync(oldPath: string, newPath: string): void
  export function rmSync(path: string, options?: { recursive?: boolean; force?: boolean }): void
  export function utimesSync(path: string, atime: Date | number, mtime: Date | number): void
  export function mkdtempSync(prefix: string): string
  export function openSync(path: string, flags: string): number
  export function readSync(
    fd: number,
    buffer: Uint8Array,
    offset: number,
    length: number,
    position: number | null
  ): number
  export function closeSync(fd: number): void
}

declare module 'node:os' {
  export function homedir(): string
  export function hostname(): string
  export function tmpdir(): string
}

declare module 'node:path' {
  export const sep: string
  export function join(...paths: string[]): string
  export function resolve(...paths: string[]): string
  export function dirname(p: string): string
  export function basename(p: string): string
  export function normalize(p: string): string
}

declare module 'node:http' {
  export interface IncomingMessage {
    statusCode?: number
    headers: Record<string, string | string[] | undefined>
    on(event: 'data', listener: (chunk: Uint8Array | string) => void): this
    on(event: 'end', listener: () => void): this
    on(event: 'error', listener: (err: Error) => void): this
    resume(): void
    destroy(err?: Error): void
  }
  export interface ClientRequest {
    on(event: 'error', listener: (err: Error) => void): this
    on(event: 'timeout', listener: () => void): this
    setTimeout(timeout: number, callback?: () => void): this
    write(chunk: string | Uint8Array): boolean
    end(data?: string | Uint8Array): void
    destroy(err?: Error): void
  }
  export interface RequestOptions {
    protocol?: string
    hostname?: string
    port?: number | string
    path?: string
    method?: string
    headers?: Record<string, string | number>
    timeout?: number
  }
  export function request(
    options: RequestOptions,
    callback?: (res: IncomingMessage) => void
  ): ClientRequest
}

declare module 'node:https' {
  import type { ClientRequest, IncomingMessage, RequestOptions } from 'node:http'
  export function request(
    options: RequestOptions,
    callback?: (res: IncomingMessage) => void
  ): ClientRequest
}

declare module 'node:child_process' {
  export interface ExecFileOptions {
    timeout?: number
    maxBuffer?: number
    windowsHide?: boolean
    env?: Record<string, string | undefined>
  }
  export function execFile(
    file: string,
    args: readonly string[],
    options: ExecFileOptions,
    callback: (error: Error | null, stdout: string, stderr: string) => void
  ): void
}
