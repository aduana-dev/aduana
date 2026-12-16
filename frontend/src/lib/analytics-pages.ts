import type { Me } from "@/lib/api"
import { can } from "@/lib/auth"

// The Analytics pages, each behind a permission of its own, in sidebar order.
export const analyticsPages = [
  { to: "/analytics", label: "Overview", permission: "analytics:overview" },
  { to: "/analytics/security", label: "Security", permission: "analytics:security" },
  { to: "/analytics/advisory", label: "Advisory", permission: "analytics:advisory" },
  { to: "/analytics/activity", label: "Activity", permission: "analytics:activity" },
  { to: "/analytics/images", label: "Images", permission: "analytics:images" },
  { to: "/analytics/domains", label: "Domains", permission: "analytics:domains" },
] as const

// allowedAnalyticsPages lists the pages someone may open.
export function allowedAnalyticsPages(me: Me | null | undefined) {
  return analyticsPages.filter((p) => can(me, p.permission))
}
