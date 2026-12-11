# RSSFeed Plugin [![build](https://github.com/kijuky/mattermost-plugin-rssfeed/actions/workflows/build.yml/badge.svg)](https://github.com/kijuky/mattermost-plugin-rssfeed/actions/workflows/build.yml)

This plugin allows a user to subscribe a channel to an RSS, Atom or JSON Feed.

It is tested with Mattermost 12.1.

## Getting Started
Upload `tar.gz` to Mattermost using the plugin screen.
Plugin uploads must be enabled with `PluginSettings.EnableUploads` in `config.json` or the `MM_PLUGINSETTINGS_ENABLEUPLOADS` environment variable.

To use the plugin, navigate to the channel you want subscribed and use the following commands:
```
/feed help                  // to see the help menu
/feed subscribe <url>       // to subscribe the channel to an RSS feed
/feed sub <url>             // to subscribe the channel to an RSS feed
/feed unsubscribe <url>     // to unsubscribe the channel from an RSS feed
/feed unsub <url>           // to unsubscribe the channel from an RSS feed
/feed list                  // to list the feeds the channel is subscribed to
```

## Developers
Clone the repository:
```
git clone https://github.com/kijuky/mattermost-plugin-rssfeed
```

Build your plugin with Go:
```
make dist
```

This will produce a single plugin file (with support for multiple architectures) for upload to your Mattermost server:

```
dist/rssfeed-<version>.tar.gz
```

To release, push a tag such as `v1.2.3`. The plugin is built with that version and attached to a GitHub release.
