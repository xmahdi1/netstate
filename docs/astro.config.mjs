import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

export default defineConfig({
  integrations: [
    starlight({
      title: 'NetState',
      description: 'Learn the NetState workflow and find the commands for your platform.',
      social: [
        { icon: 'github', label: 'GitHub', href: 'https://github.com/xmahdi1/netstate' },
      ],
      customCss: ['./src/styles/netstate.css'],
      sidebar: [
        { label: 'Getting started', items: ['getting-started/quickstart', 'getting-started/network-workflow'] },
        { label: 'Platforms', items: ['platforms/linux-frr', 'platforms/nokia-srlinux'] },
        { label: 'Concepts', items: ['concepts/workspaces'] },
        { label: 'Tasks', items: ['tasks/write-ipv4-intent', 'tasks/preview-mixed-network', 'tasks/run-linux-lab', 'tasks/discover-linux-lab', 'tasks/adopt-an-interface', 'tasks/plan-and-drift', 'tasks/apply-a-lab-change', 'tasks/recover-a-lab-change'] },
        { label: 'Reference', items: ['reference/cli', 'reference/workspace', 'reference/platforms', 'reference/rest-api'] },
      ],
    }),
  ],
});
