// The icons the app uses, as SVG paths: the icon font has 7,000 more, and every
// first visit downloaded all of them. Import an icon here before using it;
// check-icons.mjs fails the build for one that is missing.
import { h } from "vue";
import { aliases, mdi } from "vuetify/iconsets/mdi-svg";
import {
  mdiAccountCircle,
  mdiAccountRemove,
  mdiAlertCircle,
  mdiCalculator,
  mdiCheck,
  mdiCheckCircle,
  mdiCheckDecagram,
  mdiClose,
  mdiCloudUploadOutline,
  mdiContentDuplicate,
  mdiFilePdfBox,
  mdiLogout,
  mdiMinus,
  mdiReceiptTextOutline,
  mdiShieldAccountOutline,
  mdiStar,
} from "@mdi/js";

const paths = {
  "mdi-account-circle": mdiAccountCircle,
  "mdi-account-remove": mdiAccountRemove,
  "mdi-alert-circle": mdiAlertCircle,
  "mdi-calculator": mdiCalculator,
  "mdi-check": mdiCheck,
  "mdi-check-circle": mdiCheckCircle,
  "mdi-check-decagram": mdiCheckDecagram,
  "mdi-close": mdiClose,
  "mdi-cloud-upload-outline": mdiCloudUploadOutline,
  "mdi-content-duplicate": mdiContentDuplicate,
  "mdi-file-pdf-box": mdiFilePdfBox,
  "mdi-logout": mdiLogout,
  "mdi-minus": mdiMinus,
  "mdi-receipt-text-outline": mdiReceiptTextOutline,
  "mdi-shield-account-outline": mdiShieldAccountOutline,
  "mdi-star": mdiStar,
};

function Icon(props) {
  return h(mdi.component, { ...props, icon: paths[props.icon] });
}
Icon.inheritAttrs = false;

export const icons = {
  defaultSet: "mdi",
  aliases, // Vuetify's own icons: checkboxes, menus, paging
  sets: { mdi: { component: Icon } },
};
