/**
 * Ekspor kontrak bersama ke JSON yang dibaca Go API (apps/api/internal/contract/contract.json).
 *
 * Sumber kebenarannya tetap di TypeScript: status dan transisi di `src/types/contracts.ts`,
 * meja dan slot dummy di `src/lib/office/*`. Go tidak bisa membaca file `.ts`, dan menyalin
 * daftar itu dengan tangan berarti dua salinan yang suatu hari berbeda tanpa ada yang tahu.
 * Jadi Go menyematkan (go:embed) file hasil ekspor ini, dan:
 *
 *   npm run contract:export   menulis ulang file-nya
 *   npm run contract:check    gagal bila file-nya tidak sama dengan hasil ekspor (CI)
 *
 * `fixtures` berisi keluaran `assignDesks` untuk beberapa masukan, supaya port Go dari
 * kebijakan meja diuji terhadap hasil TypeScript yang sebenarnya, bukan terhadap tebakan.
 *
 * Bentuk lintas bahasa (JSON Schema / OpenAPI) menggantikan file ini saat
 * `packages/contracts` dibuat (catatan implementasi ADR-009).
 */
import { readFileSync, writeFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import {
  AGENT_DIVISIONS,
  AGENT_ROLES,
  AGENT_STATUSES,
  AGENT_STATUSES_WITH_PEER,
  DIVISION_LABEL,
  TASK_STATUSES,
  TASK_TRANSITIONS,
  TERMINAL_TASK_STATUSES,
  EVENT_TYPES,
  type AgentDivision,
  type AgentRole,
} from '../src/types/contracts'
import { CEO_ROOM_ROLES, DESKS, OVERFLOW_ORDER, assignDesks, deskSeatWorld } from '../src/lib/office/layout'
import { dummyRoster } from '../src/lib/office/dummy-roster'

const OUT = fileURLToPath(new URL('../../api/internal/contract/contract.json', import.meta.url))

type Member = { name: string; division: AgentDivision; role: AgentRole; busy: boolean }

const SEED: Member[] = [
  { name: 'supervisor', division: 'exec', role: 'orchestrator', busy: false },
  { name: 'pm', division: 'exec', role: 'manager', busy: false },
  { name: 'finance', division: 'exec', role: 'finance', busy: false },
  { name: 'developer', division: 'tech', role: 'backend', busy: false },
  { name: 'qa', division: 'tech', role: 'qa', busy: false },
  { name: 'research', division: 'tech', role: 'researcher', busy: false },
  { name: 'marketing', division: 'growth', role: 'marketing', busy: false },
]

/** Lebih banyak agent daripada meja: yang terakhir harus mendapat null. */
const CROWD: Member[] = Array.from({ length: DESKS.length + 2 }, (_, i) => ({
  name: `agent-${String(i).padStart(2, '0')}`,
  division: AGENT_DIVISIONS[i % AGENT_DIVISIONS.length],
  role: i === 0 ? 'ceo' : 'backend',
  busy: i % 3 === 0,
}))

/** Urutan nama dengan '-' dan angka: compareNames di Go harus sama dengan localeCompare. */
const NAME_ORDER: Member[] = ['ab', 'a-b', 'a1', 'b', 'a', 'a-1', 'z9', 'z-a'].map((name) => ({
  name,
  division: 'tech',
  role: 'backend',
  busy: false,
}))

function fixture(name: string, members: Member[]) {
  const out = assignDesks(members)
  return { name, members, expected: Object.fromEntries(members.map((m) => [m.name, out.get(m.name) ?? null])) }
}

function round(n: number) {
  // Angka koordinat dibulatkan supaya file stabil antar mesin dan mudah dibaca di diff.
  return Math.round(n * 1e6) / 1e6
}

export function buildContract() {
  return {
    $comment: 'DIBANGKITKAN oleh apps/web/scripts/export-contract.ts — jangan diedit tangan. npm run contract:export',
    agent_divisions: AGENT_DIVISIONS,
    division_labels: DIVISION_LABEL,
    agent_roles: AGENT_ROLES,
    agent_statuses: AGENT_STATUSES,
    agent_statuses_with_peer: [...AGENT_STATUSES_WITH_PEER],
    task_statuses: TASK_STATUSES,
    terminal_task_statuses: [...TERMINAL_TASK_STATUSES],
    task_transitions: TASK_TRANSITIONS,
    event_types: [...EVENT_TYPES],
    office: {
      ceo_room_roles: CEO_ROOM_ROLES,
      overflow_order: OVERFLOW_ORDER,
      desks: [...DESKS]
        .sort((a, b) => a.index - b.index)
        .map((d) => {
          const seat = deskSeatWorld(d)
          return {
            index: d.index,
            division: d.division,
            seat: d.seat,
            level: d.level,
            seat_x: round(seat.x),
            seat_z: round(seat.z),
            seat_facing: round(seat.facing),
          }
        }),
      dummies: dummyRoster().map((d) => ({
        slot_id: d.avatarId,
        display_name: d.name,
        division: d.division,
        x: round(d.x),
        z: round(d.z),
        level: d.level,
        facing: round(d.facing),
        activity: d.activity,
        anchored: !!d.anchored,
      })),
    },
    fixtures: {
      desk_assignment: [fixture('seed-7-agent', SEED), fixture('crowd-overflow', CROWD), fixture('name-order', NAME_ORDER)],
    },
  }
}

const text = JSON.stringify(buildContract(), null, 2) + '\n'

if (process.argv.includes('--check')) {
  let current = ''
  try {
    current = readFileSync(OUT, 'utf8')
  } catch {
    // file belum ada: dilaporkan sebagai beda di bawah
  }
  if (current !== text) {
    console.error(`contract.json tidak sama dengan kontrak TypeScript.\n  Jalankan: npm run contract:export\n  File: ${OUT}`)
    process.exit(1)
  }
  console.log('contract.json sesuai dengan kontrak TypeScript')
} else {
  writeFileSync(OUT, text)
  console.log(`ditulis ${OUT}`)
}
