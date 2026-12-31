import { createApp } from "vue";
import { createVuetify } from "vuetify";
import "vuetify/styles";
import { icons } from "./icons";
import router from "./router";
import App from "./App.vue";

// Components are imported on demand by vite-plugin-vuetify (autoImport), so
// only what the views use ends up in the bundle.
const vuetify = createVuetify({ icons, theme: { defaultTheme: "light" } });

createApp(App).use(vuetify).use(router).mount("#app");
