<script lang="ts">
  import { onDestroy } from 'svelte';
  import type { TrustLevel, TrustState } from '@ai-bridge/core';
  import type { AiStore } from './store';

  interface Props {
    store: AiStore;
    /** 是否显示信任度切换。 */
    showTrust?: boolean;
    placeholder?: string;
  }

  let { store, showTrust = true, placeholder = '告诉 AI 你想做什么…' }: Props = $props();

  let input = $state('');
  let text = $state('');
  let trust = $state<TrustState>(store.get().trust);
  let pending = $state(false);

  const unsubTrust = store.handle.onTrust((t) => { trust = t; });

  const unsubMsg = store.handle.client.onMessage((msg) => {
    if (msg.type === 'chat.delta') {
      text += msg.text;
      pending = true;
    } else if (msg.type === 'chat.done') {
      pending = false;
    } else if (msg.type === 'chat.error') {
      pending = false;
      text += `\n\n⚠ ${msg.message}`;
    } else if (msg.type === 'turn.started') {
      pending = true;
      text = '';
    }
  });

  onDestroy(() => { unsubTrust(); unsubMsg(); });

  function submit(e: SubmitEvent) {
    e.preventDefault();
    const v = input.trim();
    if (!v) return;
    store.send(v);
    input = '';
  }

  const LEVELS: Array<{ level: TrustLevel; label: string }> = [
    { level: 1, label: '指引' },
    { level: 2, label: '提示' },
    { level: 3, label: '提交' },
  ];
</script>

<div class="aib-chat">
  {#if showTrust}
    <div class="aib-trust">
      {#each LEVELS as l (l.level)}
        <button
          type="button"
          class:active={trust.level === l.level}
          disabled={trust.ceiling !== null && l.level > trust.ceiling}
          onclick={() => store.setTrust(l.level)}
        >{l.label}</button>
      {/each}
    </div>
  {/if}

  <div class="aib-log">
    {#if text}
      <pre>{text}</pre>
    {:else}
      <span class="aib-hint">开始对话，AI 会帮你操作这个页面。</span>
    {/if}
  </div>

  <form onsubmit={submit}>
    <input bind:value={input} placeholder={placeholder} disabled={pending} />
    <button type="submit" disabled={pending || !input.trim()}>发送</button>
  </form>
</div>

<style>
  .aib-chat { display: flex; flex-direction: column; gap: 8px; font: 13px/1.5 system-ui, sans-serif; }
  .aib-trust { display: flex; gap: 4px; }
  .aib-trust button { flex: 1; padding: 4px 8px; border: 1px solid #d1d5db; border-radius: 4px; background: #fff; cursor: pointer; }
  .aib-trust button.active { background: #2563eb; color: #fff; border-color: #2563eb; }
  .aib-trust button:disabled { opacity: .4; cursor: not-allowed; }
  .aib-log { min-height: 60px; padding: 8px; background: #f9fafb; border-radius: 6px; }
  .aib-log pre { margin: 0; white-space: pre-wrap; word-break: break-word; font: inherit; }
  .aib-hint { color: #9ca3af; }
  form { display: flex; gap: 6px; }
  input { flex: 1; padding: 6px 8px; border: 1px solid #d1d5db; border-radius: 4px; font: inherit; }
  button[type=submit] { padding: 6px 14px; background: #2563eb; color: #fff; border: 0; border-radius: 4px; cursor: pointer; font: inherit; }
  button[type=submit]:disabled { opacity: .4; cursor: not-allowed; }
</style>
