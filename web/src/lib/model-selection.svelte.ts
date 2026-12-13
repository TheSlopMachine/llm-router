// The rows picked in a model list, by full model id: model names repeat across providers.
export class ModelSelection {
  keys = $state<string[]>([])

  has(key: string): boolean {
    return this.keys.includes(key)
  }

  set(key: string, on: boolean): void {
    this.keys = on ? [...new Set([...this.keys, key])] : this.keys.filter((other) => other !== key)
  }

  covers(visible: string[]): boolean {
    return visible.length > 0 && visible.every((key) => this.keys.includes(key))
  }

  toggleAll(visible: string[]): void {
    this.keys = this.covers(visible)
      ? this.keys.filter((key) => !visible.includes(key))
      : [...new Set([...this.keys, ...visible])]
  }

  clear(): void {
    this.keys = []
  }
}
