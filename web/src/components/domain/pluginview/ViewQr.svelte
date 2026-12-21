<script lang="ts">
  import qrcode from 'qrcode-generator'

  let { value, size }: { value: string; size: number } = $props()

  // The generator only emits rect paths from the encoded value, so the markup holds no
  // plugin text.
  const svg = $derived.by(() => {
    const code = qrcode(0, 'M')
    code.addData(value, 'Byte')
    code.make()
    return code.createSvgTag({ cellSize: 4, margin: 2, scalable: true })
  })
</script>

<div class="qr" style:width="{size}px" style:height="{size}px" role="img" aria-label={value}>
  {@html svg}
</div>

<style>
  .qr {
    background: white;
  }

  .qr :global(svg) {
    width: 100%;
    height: 100%;
  }
</style>
