import { Box, Database, GitBranch, Globe, MessagesSquare, Package, Zap, type LucideIcon } from "lucide-react"

// An app's kind gives it its icon and colour, so it looks the same on the projects page and on
// the canvas. None of the colours is green, yellow or red, which say how an app is doing.
export type AppKind = "app" | "repo" | "database" | "cache" | "queue" | "web" | "image"

export const kindIcon: Record<AppKind, LucideIcon> = {
  app: Box, repo: GitBranch, database: Database, cache: Zap, queue: MessagesSquare, web: Globe, image: Package,
}

export const kindColor: Record<AppKind, string> = {
  app: "var(--ctp-peach)", repo: "var(--ctp-peach)", database: "var(--ctp-mauve)", cache: "var(--ctp-pink)",
  queue: "var(--ctp-teal)", web: "var(--ctp-sapphire)", image: "var(--ctp-lavender)",
}

// appKind guesses what an app is from its image, for one whose technology isn't known.
export function appKind(app: { image?: string; fromRepo?: boolean }): AppKind {
  if (app.fromRepo) return "repo"
  const image = app.image?.toLowerCase().split("/").pop() ?? ""
  if (/^(postgres|postgis|mysql|mariadb|mongo|cockroach|clickhouse|timescale)/.test(image)) return "database"
  if (/^(redis|valkey|keydb|memcached|dragonfly)/.test(image)) return "cache"
  if (/^(rabbitmq|nats|kafka|redpanda|mosquitto|emqx)/.test(image)) return "queue"
  if (/^(nginx|caddy|httpd|traefik|envoy|haproxy)/.test(image)) return "web"
  return "image"
}
