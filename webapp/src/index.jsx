// Entry point for the IA Gateway Plugin webapp component.
// This minimal stub registers the plugin with the Mattermost webapp registry.
// Extend this file to add custom UI components (e.g. bot message styling).

import { id as pluginId } from "./manifest";

class IAGatewayPlugin {
  /**
   * initialize is called by the Mattermost webapp when the plugin is activated.
   * @param {Object} registry - The Mattermost plugin registry.
   * @param {Object} store    - The Redux store.
   */
  initialize(registry, store) {
    // eslint-disable-line no-unused-vars
    // Post type renderer for bot replies tagged with type "custom_ia_reply".
    // Uncomment and implement a React component to customise the appearance of AI replies.
    //
    // import IAReplyPost from './components/ia_reply_post';
    // registry.registerPostTypeComponent('custom_ia_reply', IAReplyPost);
    // You can also add a channel header button, a sidebar component, etc.
  }

  uninitialize() {
    // Cleanup logic when the plugin is deactivated (if needed).
  }
}

window.registerPlugin(pluginId, new IAGatewayPlugin());
