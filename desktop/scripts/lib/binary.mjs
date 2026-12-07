// 可执行格式的静态解析，只覆盖本项目用到的子集：ELF64 小端、64 位 Mach-O（含 fat）、PE32 / PE32+。
//
// 用途：
//   1. 从 npm 发行包里只挑出 initdb / pg_ctl / postgres 真正需要的文件，并按"被引用的名字"落盘，
//      从而去掉发行包里的符号链接——Windows 安装器与跨平台 zip 都不保证保留符号链接，
//      而 PostgreSQL 运行时按名字查找依赖（见 scripts/prepare-backend.mjs）。
//   2. 打包后校验后端资源确实是目标平台、目标架构的可执行文件（见 scripts/lib/verify.mjs）。
import fs from 'node:fs'

// ---------- ELF ----------

const ELF_SHT_DYNAMIC = 6
const ELF_DT_NEEDED = 1
const ELF_DT_SONAME = 14

/**
 * @param {Buffer} buf
 * @returns {{ machine: number, needed: string[], soname: string | null }}
 *   machine：0x3e = x86-64，0xb7 = AArch64
 */
export function parseElf(buf) {
  if (buf.length < 64 || buf.readUInt32BE(0) !== 0x7f454c46) throw new Error('不是 ELF 文件')
  if (buf[4] !== 2 || buf[5] !== 1) throw new Error(`不支持的 ELF 类型（仅支持 ELF64 小端）：class=${buf[4]} data=${buf[5]}`)

  const machine = buf.readUInt16LE(0x12)
  const shoff = Number(buf.readBigUInt64LE(0x28))
  const shentsize = buf.readUInt16LE(0x3a)
  const shnum = buf.readUInt16LE(0x3c)
  const sections = []
  for (let i = 0; i < shnum; i++) {
    const o = shoff + i * shentsize
    sections.push({
      type: buf.readUInt32LE(o + 4),
      offset: Number(buf.readBigUInt64LE(o + 0x18)),
      size: Number(buf.readBigUInt64LE(o + 0x20)),
      link: buf.readUInt32LE(o + 0x28),
    })
  }
  const dyn = sections.find((s) => s.type === ELF_SHT_DYNAMIC)
  if (!dyn) return { machine, needed: [], soname: null }

  const strTab = sections[dyn.link]
  const cstr = (off) => {
    const start = strTab.offset + off
    const end = buf.indexOf(0, start)
    return buf.toString('utf8', start, end < 0 ? buf.length : end)
  }

  const needed = []
  let soname = null
  for (let o = dyn.offset; o + 16 <= dyn.offset + dyn.size; o += 16) {
    const tag = Number(buf.readBigInt64LE(o))
    const val = Number(buf.readBigUInt64LE(o + 8))
    if (tag === ELF_DT_NEEDED) needed.push(cstr(val))
    else if (tag === ELF_DT_SONAME) soname = cstr(val)
    else if (tag === 0) break
  }
  return { machine, needed, soname }
}

// ---------- Mach-O ----------

const MH_CPU = { 0x01000007: 'x86_64', 0x0100000c: 'arm64' }
const LC_LOAD_DYLIB = 0xc
const LC_LOAD_WEAK_DYLIB = 0x32
const LC_ID_DYLIB = 0xd

function machoCstr(buf, off) {
  const end = buf.indexOf(0, off)
  return buf.toString('utf8', off, end < 0 ? buf.length : end)
}

function parseThinMachO(buf, base) {
  if (buf.readUInt32LE(base) !== 0xfeedfacf) throw new Error('不支持的 Mach-O 文件（仅支持 64 位）')
  const cputype = buf.readUInt32LE(base + 4)
  const ncmds = buf.readUInt32LE(base + 16)
  let off = base + 32
  const out = { arch: MH_CPU[cputype] ?? `cpu${cputype}`, needed: [], id: null, codeSignature: false }
  for (let i = 0; i < ncmds; i++) {
    const cmd = buf.readUInt32LE(off)
    const size = buf.readUInt32LE(off + 4)
    // 精确匹配命令码：带 LC_REQ_DYLD 标志的 0x8000000c 是 LC_REEXPORT_DYLIB（名字为空），不是依赖。
    // 字符串偏移相对命令起点（不是相对 offset 字段）；发行包里有个 name.offset=1 的空 LC_LOAD_WEAK_DYLIB
    // 占位命令（dyld 会忽略），偏移小于 dylib_command 结构体大小时视为无效依赖跳过。
    const nameOff = buf.readUInt32LE(off + 8)
    if ((cmd === LC_LOAD_DYLIB || cmd === LC_LOAD_WEAK_DYLIB) && nameOff >= 24) out.needed.push(machoCstr(buf, off + nameOff))
    else if (cmd === LC_ID_DYLIB && nameOff >= 24) out.id = machoCstr(buf, off + nameOff)
    else if (cmd === 0x1d) out.codeSignature = true
    off += size
  }
  return out
}

/**
 * 解析 Mach-O；fat（通用二进制）返回每个架构切片的偏移。
 * @returns {{ kind: 'thin' | 'fat', slices: Array<{ arch: string, offset: number, size: number, needed: string[], id: string | null }> }}
 */
export function parseMachO(buf) {
  const magic = buf.readUInt32BE(0)
  if (magic !== 0xcafebabe && magic !== 0xcafebabf) {
    return { kind: 'thin', slices: [{ offset: 0, size: buf.length, ...parseThinMachO(buf, 0) }] }
  }
  const is64 = magic === 0xcafebabf
  const count = buf.readUInt32BE(4)
  const slices = []
  for (let i = 0; i < count; i++) {
    const base = 8 + i * (is64 ? 32 : 20)
    const cputype = buf.readInt32BE(base)
    const offset = is64 ? Number(buf.readBigUInt64BE(base + 8)) : buf.readUInt32BE(base + 8)
    const size = is64 ? Number(buf.readBigUInt64BE(base + 16)) : buf.readUInt32BE(base + 12)
    slices.push({ arch: MH_CPU[cputype] ?? `cpu${cputype}`, offset, size, ...parseThinMachO(buf, offset) })
  }
  return { kind: 'fat', slices }
}

/** 从 fat 二进制中取出单个架构切片（等价于 lipo -thin；切片自带完整签名，可独立使用）。 */
export function thinMachO(src, dst, arch) {
  const buf = fs.readFileSync(src)
  const info = parseMachO(buf)
  const slice = info.slices.find((s) => s.arch === arch)
  if (!slice) throw new Error(`${src} 不包含 ${arch} 架构`)
  fs.writeFileSync(dst, buf.subarray(slice.offset, slice.offset + slice.size))
}

// ---------- PE ----------

/**
 * 解析 PE 文件头与导入表。
 * @returns {{ machine: number, imports: string[] }} machine：0x8664 = x64，0xaa64 = arm64
 */
export function parsePe(buf) {
  if (buf.length < 0x40 || buf.readUInt16LE(0) !== 0x5a4d) throw new Error('不是 PE 文件')
  const pe = buf.readUInt32LE(0x3c)
  if (buf.readUInt32LE(pe) !== 0x00004550) throw new Error('PE 签名错误')
  const coff = pe + 4
  const machine = buf.readUInt16LE(coff)
  const nsections = buf.readUInt16LE(coff + 2)
  const optSize = buf.readUInt16LE(coff + 16)
  const opt = coff + 20
  const magic = buf.readUInt16LE(opt)
  if (magic !== 0x20b && magic !== 0x10b) throw new Error(`不支持的 PE 可选头：${magic.toString(16)}`)
  const dataDir = opt + (magic === 0x20b ? 112 : 96)

  const sections = []
  for (let i = 0; i < nsections; i++) {
    const o = opt + optSize + i * 40
    sections.push({ va: buf.readUInt32LE(o + 12), size: Math.max(buf.readUInt32LE(o + 8), buf.readUInt32LE(o + 16)), raw: buf.readUInt32LE(o + 20) })
  }
  const rvaToOffset = (rva) => {
    const s = sections.find((x) => rva >= x.va && rva < x.va + x.size)
    if (!s) throw new Error(`RVA ${rva} 不在任何节内`)
    return rva - s.va + s.raw
  }
  const cstr = (off) => {
    const end = buf.indexOf(0, off)
    return buf.toString('utf8', off, end < 0 ? buf.length : end)
  }

  const imports = []
  const importRva = buf.readUInt32LE(dataDir + 8)
  if (importRva !== 0) {
    for (let o = rvaToOffset(importRva); ; o += 20) {
      const nameRva = buf.readUInt32LE(o + 12)
      if (nameRva === 0) break
      imports.push(cstr(rvaToOffset(nameRva)))
    }
  }
  return { machine, imports }
}

/** PE 导入的 DLL 名。 */
export function parsePeImports(buf) {
  return parsePe(buf).imports
}

// ---------- 格式识别 ----------

/** 按魔数识别可执行文件格式（通用二进制按 Mach-O 处理）；不是可执行文件时返回 null。 */
export function fileFormat(buf) {
  if (buf.length >= 4) {
    if (buf.readUInt32BE(0) === 0x7f454c46) return 'elf'
    if (buf.readUInt32BE(0) === 0xcafebabe || buf.readUInt32BE(0) === 0xcafebabf) return 'macho'
    if ([0xfeedface, 0xfeedfacf, 0xcefaedfe, 0xcffaedfe].includes(buf.readUInt32LE(0))) return 'macho'
  }
  if (buf.length >= 2 && buf.readUInt16LE(0) === 0x5a4d) return 'pe'
  return null
}

/**
 * 判断一个文件是不是指定平台、指定架构的可执行文件（或动态库）。
 * @param {Buffer} buf
 * @param {{ platform: 'darwin' | 'linux' | 'win32', arch: 'x64' | 'arm64' }} target
 * @returns {boolean}
 */
export function isExecutableFor(buf, target) {
  if (buf.length < 64) return false
  if (target.platform === 'darwin') {
    if (fileFormat(buf) !== 'macho') return false
    const info = parseMachO(buf)
    return info.kind === 'thin' && info.slices[0].arch === (target.arch === 'arm64' ? 'arm64' : 'x86_64')
  }
  if (target.platform === 'linux') {
    if (fileFormat(buf) !== 'elf') return false
    return parseElf(buf).machine === (target.arch === 'arm64' ? 0xb7 : 0x3e)
  }
  if (fileFormat(buf) !== 'pe') return false
  return parsePe(buf).machine === (target.arch === 'arm64' ? 0xaa64 : 0x8664)
}
