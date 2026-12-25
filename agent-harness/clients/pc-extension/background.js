chrome.action.onClicked.addListener(async (tab) => {
  await chrome.sidePanel.open({ windowId: tab.windowId });
  await chrome.sidePanel.setOptions({ tabId: tab.id, enabled: true, path: "sidepanel.html" });
});
