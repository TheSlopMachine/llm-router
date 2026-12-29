// Picked row keys backed by a replaced Set so lookups stay O(1) on large lists
// and bulk updates notify subscribers once.
export class RowSelection<T> {
  #keys = $state.raw<ReadonlySet<T>>(new Set())

  get size(): number {
    return this.#keys.size
  }

  has(key: T): boolean {
    return this.#keys.has(key)
  }

  set(key: T, on: boolean): void {
    if (on === this.#keys.has(key)) return
    const next = new Set(this.#keys)
    if (on) next.add(key)
    else next.delete(key)
    this.#keys = next
  }

  covers(visible: ReadonlyArray<T>): boolean {
    return visible.length > 0 && visible.every((key) => this.#keys.has(key))
  }

  toggleAll(visible: ReadonlyArray<T>): void {
    if (visible.length === 0) return
    const next = new Set(this.#keys)
    if (this.covers(visible)) {
      for (const key of visible) next.delete(key)
    } else {
      for (const key of visible) next.add(key)
    }
    this.#keys = next
  }

  retain(present: ReadonlySet<T>): void {
    if (this.#keys.size === 0) return
    let changed = false
    const next = new Set<T>()
    for (const key of this.#keys) {
      if (present.has(key)) next.add(key)
      else changed = true
    }
    if (changed) this.#keys = next
  }

  clear(): void {
    if (this.#keys.size === 0) return
    this.#keys = new Set()
  }
}
