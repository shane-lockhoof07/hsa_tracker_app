<template>
  <div v-if="session.current">
    <h1 class="text-h5 mb-4">Add receipts to {{ session.current.name }}</h1>
    <v-alert v-if="!session.canWrite" type="info" variant="tonal">You can view this account but not add to it.</v-alert>
    <template v-else>
      <v-card
        class="drop pa-8 text-center mb-6"
        :class="{ over: dragging }"
        variant="outlined"
        @dragover.prevent="dragging = true"
        @dragleave.prevent="dragging = false"
        @drop.prevent="drop"
      >
        <v-icon size="48" color="purple">mdi-cloud-upload-outline</v-icon>
        <div class="my-3">Drop photos or PDFs of receipts here, or</div>
        <v-btn color="purple-darken-2" @click="picker.click()">Choose files</v-btn>
        <input ref="picker" type="file" multiple accept="image/*,.heic,application/pdf" hidden @change="pick" />
        <div class="text-caption mt-3">JPEG, PNG, WebP, HEIC or PDF, up to 20 MB each. A model reads each one now; a stronger one re-checks it overnight.</div>
      </v-card>

      <v-list v-if="items.length" lines="two">
        <v-list-item v-for="(it, i) in items" :key="i" :title="it.name">
          <template #prepend>
            <v-progress-circular v-if="it.state === 'reading'" indeterminate size="24" class="mr-4" />
            <v-icon v-else :color="icon(it).color" class="mr-4">{{ icon(it).name }}</v-icon>
          </template>
          <v-list-item-subtitle>
            <template v-if="it.state === 'reading'">Reading…</template>
            <template v-else-if="it.receipt">
              {{ it.receipt.vendor }} · {{ it.receipt.date }} · {{ dollars(it.receipt.total_amount) }} · {{ it.receipt.hsa_status }}
              <span v-if="it.receipt.needs_review"> · flagged for a look</span>
            </template>
            <template v-else>{{ it.message }}</template>
          </v-list-item-subtitle>
        </v-list-item>
      </v-list>
    </template>
  </div>
</template>

<script setup>
import { ref } from "vue";
import { api } from "../services/api";
import { session } from "../stores/session";
import { dollars } from "../format";

const picker = ref(null);
const dragging = ref(false);
const items = ref([]);

function icon(it) {
  if (it.state === "done") return { name: "mdi-check-circle", color: "green" };
  if (it.state === "duplicate") return { name: "mdi-content-duplicate", color: "amber-darken-2" };
  return { name: "mdi-alert-circle", color: "red" };
}

// One at a time: each upload is a model call, and the spend limit should
// stop the next one cleanly rather than racing it.
async function send(files) {
  const aid = session.current.id;
  for (const file of files) {
    const it = { name: file.name, state: "reading" };
    items.value.unshift(it);
    const entry = items.value[0];
    try {
      entry.receipt = await api.upload(aid, file);
      entry.state = "done";
    } catch (e) {
      entry.state = e.status === 409 ? "duplicate" : "error";
      entry.message = e.status === 409 ? e.body?.message || "Already uploaded" : e.message;
    }
  }
  session.refreshAccounts();
}

function pick(e) {
  send([...e.target.files]);
  e.target.value = "";
}

function drop(e) {
  dragging.value = false;
  send([...e.dataTransfer.files]);
}
</script>

<style scoped>
.drop {
  border-style: dashed !important;
}
.drop.over {
  background: rgba(123, 31, 162, 0.06);
}
</style>
