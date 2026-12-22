// Live preview of the server's rank order (ranking.ComparePositions): the server applies the same
// order on every read, so the editor shows what the router will use.

/** orders ids best rank first; unranked ids follow in their current order */
export function orderByRank(ids: string[], rankOf: (id: string) => number | undefined): string[] {
  return ids
    .map((id, index) => ({ id, index, rank: rankOf(id) ?? 0 }))
    .sort((a, b) => {
      if (a.rank > 0 && b.rank > 0) return a.rank - b.rank
      if (a.rank > 0) return -1
      if (b.rank > 0) return 1
      return a.index - b.index
    })
    .map((entry) => entry.id)
}
