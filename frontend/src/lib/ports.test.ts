import { describe, expect, it } from "vitest"

import { formatPorts, joinPorts, parsePorts } from "@/lib/ports"

describe("ports", () => {
  it("reads and writes the same text", () => {
    for (const text of ["", "8080", "8080, 9000-9100, 53/UDP"]) {
      const ports = parsePorts(text)
      if (typeof ports === "string") throw new Error(ports)
      expect(formatPorts(ports)).toBe(text)
    }
  })
  it("says what isn't a port", () => {
    for (const text of ["http", "0", "70000", "9100-9000", "53/ICMP"]) expect(typeof parsePorts(text)).toBe("string")
  })
  it("joins what both sides of a connection allow", () => {
    const web = { protocol: "TCP" as const, port: 8080 }, dns = { protocol: "UDP" as const, port: 53 }
    expect(joinPorts([web], [web, dns])).toEqual([web, dns])
    expect(joinPorts([web], null)).toEqual([web])
    expect(joinPorts([web], [])).toEqual([]) // One side allows every port
    expect(joinPorts(null, undefined)).toEqual([])
  })
})
